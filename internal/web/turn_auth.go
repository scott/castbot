package web

import (
	"context"
	"strings"
)

// runAllowsOwnerTools reports whether a run may invoke owner-scoped account
// tools, post-run tool fences, secret request cards, or agent handoff.
// Shared-bot grantee turns and multi-human group turns are rejected so a
// workspace member chatting with a shared agent cannot exercise owner
// privileges.
func (s *Server) runAllowsOwnerTools(ctx context.Context, userID, runID, messageID string) bool {
	if userID == "" || runID == "" {
		return false
	}
	runRow, err := s.store.GetRun(ctx, userID, runID)
	if err != nil {
		return false
	}
	if messageID != "" {
		if msg, err := s.store.GetMessage(ctx, userID, messageID); err == nil {
			if msg.AuthorKind == "user" && msg.AuthorID != userID {
				return false
			}
		}
	}
	if msg, err := s.store.UserMessageForRun(ctx, userID, runID); err == nil {
		if msg.AuthorID != userID {
			return false
		}
	}
	if pid, err := s.store.PromptMessageID(ctx, userID, runID); err == nil && pid != "" {
		if pmsg, err := s.store.GetMessage(ctx, userID, pid); err == nil {
			if pmsg.AuthorKind == "user" && pmsg.AuthorID != userID {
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
		if err != nil || msg.AuthorID != userID {
			return false
		}
	}
	return true
}
