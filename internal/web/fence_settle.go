package web

import (
	"context"
	"sync"

	"github.com/scott/castbot/internal/agentskill"
	"github.com/scott/castbot/internal/chattool"
	"github.com/scott/castbot/internal/docstool"
	"github.com/scott/castbot/internal/grouptool"
	"github.com/scott/castbot/internal/handoff"
	"github.com/scott/castbot/internal/machinetool"
	"github.com/scott/castbot/internal/memorytool"
	"github.com/scott/castbot/internal/pagetool"
	"github.com/scott/castbot/internal/routinetool"
	"github.com/scott/castbot/internal/run"
	"github.com/scott/castbot/internal/secretask"
	"github.com/scott/castbot/internal/selftool"
	"github.com/scott/castbot/internal/settingstool"
)

const maxSettledRuns = 4096

type settleLock struct {
	mu   sync.Mutex
	refs int
}

func (s *Server) lockSettle(runID string) func() {
	s.settleMu.Lock()
	if s.settleAt == nil {
		s.settleAt = map[string]*settleLock{}
	}
	entry := s.settleAt[runID]
	if entry == nil {
		entry = &settleLock{}
		s.settleAt[runID] = entry
	}
	entry.refs++
	s.settleMu.Unlock()
	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.settleMu.Lock()
		entry.refs--
		if entry.refs == 0 && s.settleAt[runID] == entry {
			delete(s.settleAt, runID)
		}
		s.settleMu.Unlock()
	}
}

func (s *Server) claimSettle(runID string) bool {
	s.settleMu.Lock()
	defer s.settleMu.Unlock()
	if s.settledRuns == nil {
		s.settledRuns = map[string]struct{}{}
	}
	if _, done := s.settledRuns[runID]; done {
		return false
	}
	if len(s.settledRuns) >= maxSettledRuns {
		clear(s.settledRuns)
	}
	s.settledRuns[runID] = struct{}{}
	return true
}

// settleReplyFences parses and executes at most one top-level tool fence from
// a finished run's original agent reply. Running once per run prevents
// concurrent double execution between settleTalk and SSE writeDoneFor, and
// stopping after a single fence prevents second-order fence injection when a
// read tool (such as read_page, open_thread, or selftool) writes untrusted or
// shared content into reply.Body.
func (s *Server) settleReplyFences(job run.Job) {
	if job.UserID == "" || job.RunID == "" || job.AgentID == "" {
		return
	}
	unlock := s.lockSettle(job.RunID)
	defer unlock()
	if !s.claimSettle(job.RunID) {
		return
	}
	ctx := context.Background()
	if job.MessageID == "" {
		if msg, err := s.store.UserMessageForRun(ctx, job.UserID, job.RunID); err == nil {
			job.MessageID = msg.ID
		}
	}
	reply, err := s.store.LatestAgentReply(ctx, job.UserID, job.RunID)
	if err != nil {
		return
	}
	raw := reply.Body
	switch {
	case hasHandoffFence(raw):
		s.maybeDelegate(job)
	case hasCreateFence(raw):
		s.maybeCreate(job)
	case hasRoutineFence(raw):
		s.maybeRoutine(job)
	case hasSecretFence(raw):
		s.maybeSecret(job)
	case hasSelfFence(raw):
		s.maybeSelf(job)
	case hasGroupFence(raw):
		s.maybeGroup(job)
	case hasMachineFence(raw):
		s.maybeMachine(job)
	case hasChatFence(raw):
		s.maybeChat(job)
	case hasSettingsFence(raw):
		s.maybeSettings(job)
	case hasPageFence(raw):
		s.maybePage(job)
	case hasDocsFence(raw):
		s.maybeDocs(job)
	case hasMemoryFence(raw):
		s.maybeMemory(job)
	default:
		s.settleReactionReply(job)
	}
}

func hasHandoffFence(body string) bool  { _, _, ok := handoff.Parse(body); return ok }
func hasCreateFence(body string) bool   { _, _, ok := agentskill.Parse(body); return ok }
func hasRoutineFence(body string) bool  { _, _, ok := routinetool.Parse(body); return ok }
func hasSecretFence(body string) bool   { _, _, ok := secretask.Parse(body); return ok }
func hasSelfFence(body string) bool     { _, _, ok := selftool.Parse(body); return ok }
func hasGroupFence(body string) bool    { _, _, ok := grouptool.Parse(body); return ok }
func hasMachineFence(body string) bool  { _, _, ok := machinetool.Parse(body); return ok }
func hasChatFence(body string) bool     { _, _, ok := chattool.Parse(body); return ok }
func hasSettingsFence(body string) bool { _, _, ok := settingstool.Parse(body); return ok }
func hasPageFence(body string) bool     { _, _, ok := pagetool.Parse(body); return ok }
func hasDocsFence(body string) bool     { _, _, ok := docstool.Parse(body); return ok }
func hasMemoryFence(body string) bool   { _, _, ok := memorytool.Parse(body); return ok }
