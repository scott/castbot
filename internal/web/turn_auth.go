package web

import (
	"context"
	"strings"

	"github.com/scott/castbot/internal/store"
)

// isUntrustedOrigin reports whether a message origin comes from an external
// untrusted ingress source that must never invoke owner-scoped control-plane tools.
func isUntrustedOrigin(origin string) bool {
	switch strings.ToLower(strings.TrimSpace(origin)) {
	case "webhook", "slack", "telegram", "email", "page_action_member":
		return true
	default:
		return false
	}
}

// runAllowsOwnerTools reports whether a run may invoke owner-scoped account
// tools, post-run tool fences, secret request cards, or agent handoff.
// Shared-bot grantee turns, multi-human group turns, and runs triggered by
// external untrusted sources (webhook, slack, telegram) are rejected so
// untrusted input cannot exercise owner privileges.
func (s *Server) runAllowsOwnerTools(ctx context.Context, userID, runID, messageID string) bool {
	if userID == "" || runID == "" {
		return false
	}
	runRow, err := s.store.GetRun(ctx, userID, runID)
	if err != nil {
		return false
	}
	if runRow.RoutineRunID != "" {
		if rr, err := s.store.GetRoutineRun(ctx, userID, runRow.RoutineRunID); err == nil {
			if rr.Source == store.RoutineSourceWebhook || rr.Source == store.RoutineSourceEmail {
				return false
			}
		}
	}
	if messageID != "" {
		if msg, err := s.store.GetMessage(ctx, userID, messageID); err == nil {
			if (msg.AuthorKind == "user" && msg.AuthorID != userID) || isUntrustedOrigin(msg.Origin) {
				return false
			}
		}
	}
	if msg, err := s.store.UserMessageForRun(ctx, userID, runID); err == nil {
		if msg.AuthorID != userID || isUntrustedOrigin(msg.Origin) {
			return false
		}
	}
	if pid, err := s.store.PromptMessageID(ctx, userID, runID); err == nil && pid != "" {
		if pmsg, err := s.store.GetMessage(ctx, userID, pid); err == nil {
			if (pmsg.AuthorKind == "user" && pmsg.AuthorID != userID) || isUntrustedOrigin(pmsg.Origin) {
				return false
			}
		}
	}
	if th, err := s.store.GetThread(ctx, userID, runRow.ThreadID); err == nil && th.Kind == "group" {
		humans, err := s.store.GroupHumans(ctx, userID, th.ID)
		if err != nil {
			return false
		}
		for _, h := range humans {
			if h.ID != userID {
				return false
			}
		}
	}
	return true
}

// agentAllowsOwnerTools reports whether the active turn on agentID is
// authorized to invoke owner-scoped control-plane MCP endpoints.
// When an agent is shared with another workspace member, calls are accepted
// only while an active owner-authored run is in progress, blocking both
// grantee turns and background processes spawned by grantees after a turn ends.
// Active runs triggered by external untrusted origins are always denied.
func (s *Server) agentAllowsOwnerTools(ctx context.Context, userID, agentID string) bool {
	userID = strings.TrimSpace(userID)
	agentID = strings.TrimSpace(agentID)
	if userID == "" || agentID == "" {
		return false
	}
	rows, err := s.store.ListOpenRuns(ctx, userID)
	if err != nil {
		return false
	}
	var activeRunID string
	for _, row := range rows {
		if row.AgentID != agentID {
			continue
		}
		if !s.runAllowsOwnerTools(ctx, userID, row.ID, "") {
			return false
		}
		if row.Status == "streaming" || row.Status == "waiting_approval" {
			activeRunID = row.ID
		}
	}
	shares, err := s.store.ListShares(ctx, userID, agentID)
	if err != nil {
		return false
	}
	if len(shares) > 0 {
		if activeRunID == "" {
			return false
		}
		msg, err := s.store.UserMessageForRun(ctx, userID, activeRunID)
		if err != nil || msg.AuthorID != userID || isUntrustedOrigin(msg.Origin) {
			return false
		}
	}
	return true
}

// runAllowsWorkspaceRead permits read-only workspace knowledge access on
// workspace member turns and scheduled routines while blocking untrusted
// external ingress origins (webhook, slack, telegram).
func (s *Server) runAllowsWorkspaceRead(ctx context.Context, userID, runID, messageID string) bool {
	if userID == "" || runID == "" {
		return false
	}
	runRow, err := s.store.GetRun(ctx, userID, runID)
	if err != nil {
		return false
	}
	if runRow.RoutineRunID != "" {
		if rr, err := s.store.GetRoutineRun(ctx, userID, runRow.RoutineRunID); err == nil {
			if rr.Source == store.RoutineSourceWebhook || rr.Source == store.RoutineSourceEmail {
				return false
			}
		}
	}
	if messageID != "" {
		if msg, err := s.store.GetMessage(ctx, userID, messageID); err == nil && isUntrustedOrigin(msg.Origin) {
			return false
		}
	}
	if msg, err := s.store.UserMessageForRun(ctx, userID, runID); err == nil && isUntrustedOrigin(msg.Origin) {
		return false
	}
	if pid, err := s.store.PromptMessageID(ctx, userID, runID); err == nil && pid != "" {
		if pmsg, err := s.store.GetMessage(ctx, userID, pid); err == nil && isUntrustedOrigin(pmsg.Origin) {
			return false
		}
	}
	return true
}

// agentAllowsWorkspaceRead reports whether the active turn on agentID may read
// shared workspace knowledge. Untrusted external runs are rejected; owner and
// workspace-member shared-bot turns are allowed.
func (s *Server) agentAllowsWorkspaceRead(ctx context.Context, userID, agentID string) bool {
	userID = strings.TrimSpace(userID)
	agentID = strings.TrimSpace(agentID)
	if userID == "" || agentID == "" {
		return false
	}
	rows, err := s.store.ListOpenRuns(ctx, userID)
	if err != nil {
		return false
	}
	for _, row := range rows {
		if row.AgentID != agentID {
			continue
		}
		if !s.runAllowsWorkspaceRead(ctx, userID, row.ID, "") {
			return false
		}
	}
	return true
}
