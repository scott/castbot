package web

import (
	"context"
	"errors"
	"strings"

	"github.com/scott/castbot/internal/castcfg"
	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/risk"
	"github.com/scott/castbot/internal/run"
	"github.com/scott/castbot/internal/store"
)

// autoPermission approves a low-risk card when that tool is set to Auto.
// It runs after a routine deny and before a prompt grant. A high or
// ambiguous call stays pending for the owner.
func (s *Server) autoPermission(job run.Job, appr store.Approval) {
	if appr.Origin != "web" || appr.Status != "pending" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), decisionTimeout)
	defer cancel()
	level, ok := s.savedToolLevel(ctx, job.UserID, appr.Tool)
	if !ok || level != "auto" {
		return
	}
	decision := risk.Decide(risk.Call{Tool: appr.Tool, Args: appr.Arguments})
	if decision.Verdict != risk.Low {
		return
	}
	user, err := s.store.GetUser(ctx, job.UserID)
	if err != nil {
		return
	}
	runRow, err := s.store.GetRun(ctx, job.UserID, job.RunID)
	if err != nil || runTerminal(runRow.Status) {
		return
	}
	if _, ok := s.approveAuto(ctx, user, runRow, appr, decision.Reason); ok {
		s.runs.Hub.Notify(runRow.ID)
	}
}

func (s *Server) approveAuto(ctx context.Context, user store.User, runRow store.Run, row store.Approval, reason string) (store.Approval, bool) {
	if row.Origin != "web" || row.Status != "pending" || runTerminal(runRow.Status) {
		return row, false
	}
	claimed, ok, err := s.store.ClaimDecision(ctx, user.ID, row.ID, runRow.ID, "approved", "auto")
	if err != nil || !ok {
		return row, false
	}
	if !s.markBusy(claimed.ID) {
		return claimed, false
	}
	defer s.clearBusy(claimed.ID)
	return s.postAutoCard(ctx, user, runRow, claimed, reason)
}

func (s *Server) postAutoCard(ctx context.Context, user store.User, runRow store.Run, row store.Approval, reason string) (store.Approval, bool) {
	if err := s.postPermission(ctx, user, runRow, row.RequestID, true, true); err != nil {
		if errors.Is(err, errNoMachine) {
			next, merr := s.store.MarkNoMachine(ctx, user.ID, row.ID)
			if merr != nil {
				return row, false
			}
			return next, false
		}
		if lostPermission(err) {
			next, merr := s.store.MarkInactive(ctx, user.ID, row.ID, "user", user.ID)
			if merr != nil {
				return row, false
			}
			return next, false
		}
		_ = s.store.ReleaseDecision(ctx, user.ID, row.ID, "approved", "auto")
		return row, false
	}
	if err := s.store.MarkApprovalVia(ctx, user.ID, row.ID, store.AutoVia); err != nil {
		return row, false
	}
	if err := s.store.WriteAutoAudit(ctx, user.ID, row.ID, autoNote(reason)); err != nil {
		return row, false
	}
	if err := s.store.MarkSent(ctx, user.ID, row.ID); err != nil {
		return row, false
	}
	_ = s.store.ResumeAfterApproval(ctx, user.ID, runRow.ID)
	next, err := s.store.GetApproval(ctx, user.ID, row.ID)
	if err != nil {
		return row, true
	}
	return next, true
}

func autoNote(reason string) string {
	reason = strings.Join(strings.Fields(reason), " ")
	if len(reason) > 160 {
		reason = reason[:160]
	}
	if reason == "" {
		return "low risk"
	}
	return reason
}

// autoConnect approves and consumes a new connection card when that
// tool is set to Auto and the call is low risk. A raw HTTP or git call
// has no tool name, so it stays a card. A high or ambiguous call stays
// a card. The decision uses only this user's stored level.
func (s *Server) autoConnect(ctx context.Context, userID string, row store.ConnectApproval, call connect.Call) bool {
	tool := strings.TrimSpace(call.Tool)
	args := strings.TrimSpace(call.RiskArgs)
	if tool == "" || args == "" {
		return false
	}
	levels, err := s.store.ConnectionLevels(ctx, userID, call.Connection)
	if err != nil {
		return false
	}
	norm, good := castcfg.NormalizeLevel(levels[tool])
	if !good || norm != "auto" {
		return false
	}
	decision := risk.Decide(risk.Call{Tool: tool, Connection: call.Connection, Args: args})
	if decision.Verdict != risk.Low {
		return false
	}
	granted, claimed, err := s.store.AutoConnectApproval(ctx, userID, row.ID, tool, decision.Reason)
	if err != nil || !claimed {
		return false
	}
	ok, cerr := s.store.ConsumeConnectApproval(ctx, userID, granted.ID)
	return cerr == nil && ok
}

// savedToolLevel is the level stored for this user and tool.
// A missing row is not Auto. Another user's rows are not read.
func (s *Server) savedToolLevel(ctx context.Context, userID, tool string) (string, bool) {
	connection := ""
	for _, item := range castcfg.ShellTools() {
		if item.Name == tool {
			connection = connect.Shell
			break
		}
	}
	if connection == "" {
		for _, entry := range connect.Catalog() {
			for _, item := range entry.Tools {
				if item.Name == tool {
					connection = entry.ID
					break
				}
			}
		}
	}
	if connection == "" {
		return "", false
	}
	levels, err := s.store.ConnectionLevels(ctx, userID, connection)
	if err != nil {
		return "", false
	}
	norm, good := castcfg.NormalizeLevel(levels[tool])
	if !good {
		return "", false
	}
	return norm, true
}
