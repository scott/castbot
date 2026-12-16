package web

import (
	"context"
	"errors"
	"strings"

	"github.com/scott/castbot/internal/castcfg"
	"github.com/scott/castbot/internal/castcfg/modellist"
	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/risk"
	"github.com/scott/castbot/internal/run"
	"github.com/scott/castbot/internal/store"
)

// autoPermission approves a low-risk card when that tool is set to Auto.
// It runs after a routine deny and before a prompt grant. Rules run
// first. An ambiguous call may use the owner's model. A high result,
// or a judge that fails, stays pending for the owner.
func (s *Server) autoPermission(job run.Job, appr store.Approval) {
	defer s.autoFinished.Add(1)
	if appr.Origin != "web" || appr.Status != "pending" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), decisionTimeout)
	defer cancel()
	level, ok := s.savedToolLevel(ctx, job.UserID, appr.Tool)
	if !ok || level != "auto" {
		return
	}
	call := risk.Call{Tool: appr.Tool, Args: appr.Arguments}
	decision := risk.Decide(call)
	if decision.Verdict == risk.High {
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
	if decision.Verdict == risk.Ambiguous {
		decision = s.judgeAuto(ctx, job.UserID, runRow.AgentID, call)
	}
	if decision.Verdict != risk.Low {
		if decision.Source == risk.SourceModel {
			_ = s.store.WriteAutoReview(ctx, user.ID, appr.ID, autoDecisionNote(decision))
		}
		return
	}
	if _, ok := s.approveAuto(ctx, user, runRow, appr, autoDecisionNote(decision)); ok {
		s.bumpApprovals()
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

// judgeAuto asks the owner's model only after the rules return ambiguous.
// A missing key or a failed call leaves the rules result, which stays a card.
func (s *Server) judgeAuto(ctx context.Context, userID, agentID string, call risk.Call) risk.Result {
	base := risk.Decide(call)
	if base.Verdict != risk.Ambiguous {
		return base
	}
	judge, ok := s.autoJudge(ctx, userID, agentID)
	if !ok {
		return base
	}
	ctx, cancel := context.WithTimeout(ctx, risk.JudgeTimeout)
	defer cancel()
	return risk.DecideWith(ctx, call, judge)
}

func (s *Server) autoJudge(ctx context.Context, userID, agentID string) (risk.Judge, bool) {
	agent, err := s.store.GetAgent(ctx, userID, agentID)
	if err != nil {
		return nil, false
	}
	model := strings.TrimSpace(agent.Model)
	inf, ok := castcfg.InferenceFor(model)
	if !ok {
		return nil, false
	}
	_, value, missing := s.effectiveModelSecret(ctx, userID, model)
	if missing != "" {
		return nil, false
	}
	value = strings.TrimSpace(value)
	if !inf.Keyless && value == "" {
		return nil, false
	}
	endpoint, apiModel, ok := castcfg.ChatCompletions(model)
	if !ok {
		return nil, false
	}
	if inf.Keyless && inf.Key == "ollama" {
		if up := s.modelUpstream(); up != "" {
			endpoint = up + "/chat/completions"
		} else if base, has := modellist.OllamaBaseURL(); has {
			endpoint = base + "/chat/completions"
		} else {
			return nil, false
		}
	} else if up := s.modelUpstream(); up != "" {
		endpoint = up + "/chat/completions"
	}
	if value != "" && strings.Contains(endpoint, value) {
		return nil, false
	}
	return risk.ModelJudge{Endpoint: endpoint, APIModel: apiModel, Key: value}, true
}

func autoDecisionNote(decision risk.Result) string {
	if decision.Source == risk.SourceModel {
		return autoNote("rule ambiguous, model " + decision.Verdict + ": " + decision.Reason)
	}
	return autoNote(decision.Reason)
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
// tool is set to Auto and the call is low risk. Rules run first. An
// ambiguous call may use the owner's model. A raw HTTP or git call has
// no tool name, so it stays a card. The decision uses only this user's
// stored level.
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
	riskCall := risk.Call{Tool: tool, Connection: call.Connection, Args: args}
	decision := risk.Decide(riskCall)
	if decision.Verdict == risk.Ambiguous {
		decision = s.judgeAuto(ctx, userID, row.AgentID, riskCall)
	}
	if decision.Verdict != risk.Low {
		if decision.Source == risk.SourceModel {
			_ = s.store.RecordConnectAudit(ctx, userID, "connection.auto", row.AgentID, map[string]string{
				"connection": call.Connection,
				"tool":       tool,
				"via":        store.AutoVia,
				"rule":       risk.Ambiguous,
				"judge":      decision.Verdict,
				"note":       autoNote(decision.Reason),
			})
		}
		return false
	}
	granted, claimed, err := s.store.AutoConnectApproval(ctx, userID, row.ID, tool, autoDecisionNote(decision))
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
