package web

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/store"
)

const reconcileMax = 15 * time.Minute

func (s *Server) logger() *slog.Logger {
	s.mu.Lock()
	l := s.log
	s.mu.Unlock()
	if l != nil {
		return l
	}
	return slog.Default()
}

// SetLogger records machine timings. Tests pass a handler they can read.
// The logger must not receive tokens or message bodies.
func (s *Server) SetLogger(l *slog.Logger) {
	s.mu.Lock()
	s.log = l
	s.mu.Unlock()
}

func (s *Server) noteGuestReady(ctx context.Context, userID, agentID, microID string, d time.Duration) {
	vm, err := s.store.LiveVM(ctx, userID, agentID)
	if err != nil {
		return
	}
	events, err := s.store.ListVMEvents(ctx, userID, agentID)
	if err != nil {
		return
	}
	for _, ev := range events {
		if ev.Kind == store.EventGuestReady && ev.AgentVMID == vm.ID {
			return
		}
	}
	s.noteVM(ctx, userID, agentID, microID, store.EventGuestReady, d)
}

// noteIfEdgeResume records a running observation that this process did not wake.
// A row that is still creating is the normal boot, not a resume.
func (s *Server) noteIfEdgeResume(ctx context.Context, userID, agentID, microID, prev, next string) {
	if next == "running" && prev != "running" && prev != "creating" && prev != "" {
		s.noteVM(ctx, userID, agentID, microID, store.EventEdgeResume, 0)
	}
}

// kickProbe asks the guest for castlet health after a token is saved.
// The bootstrap response is not held open for it.
// The guest stores that token only after it reads the response, so the
// first health check can be 401. One 401 is not the end of boot.
func (s *Server) kickProbe(userID, agentID string) {
	parent := s.base
	if parent == nil {
		parent = context.Background()
	}
	go func() {
		ctx, cancel := context.WithTimeout(parent, 90*time.Second)
		defer cancel()
		vm, endpoint, token, ok := s.waitRunningGuest(ctx, userID, agentID, 2*time.Second)
		if !ok {
			return
		}
		var h host.AgentHost
		if vm.HostKind != "" {
			h, _, _ = s.hostConfigFor(vm.HostKind)
		} else {
			h, _, _ = s.hostConfigForAgentID(ctx, userID, agentID)
		}
		if h == nil {
			return
		}
		if s.probeGuest(ctx, h, userID, agentID, vm, endpoint, token, time.Time{}) {
			s.maybeGreet(ctx, userID, agentID)
		}
	}()
}

// ensureBootProbe retries a guest health probe in the background when a live
// running machine has credentials but has not recorded guest_ready yet.
// Concurrent probes and rapid repeats are skipped so /boot polling stays cheap.
func (s *Server) ensureBootProbe(ctx context.Context, userID, agentID string) {
	vm, err := s.store.LiveVM(ctx, userID, agentID)
	if err != nil || vm.State != "running" || vm.MicroVMID == "" || vm.MicroVMID == "pending" {
		return
	}
	endpoint, token, err := s.store.VMCredentials(ctx, userID, agentID)
	if err != nil || endpoint == "" || token == "" {
		return
	}
	var h host.AgentHost
	if vm.HostKind != "" {
		h, _, _ = s.hostConfigFor(vm.HostKind)
	} else {
		h, _, _ = s.hostConfigForAgentID(ctx, userID, agentID)
	}
	if h == nil {
		return
	}
	now := time.Now()
	s.probeMu.Lock()
	if s.probing[agentID] > 0 || now.Before(s.probeNext[agentID]) {
		s.probeMu.Unlock()
		return
	}
	if s.probing == nil {
		s.probing = map[string]int{}
	}
	s.probing[agentID]++
	s.probeMu.Unlock()

	parent := s.base
	if parent == nil {
		parent = context.Background()
	}
	go func() {
		defer s.endProbe(agentID)
		pctx, cancel := context.WithTimeout(parent, 30*time.Second)
		defer cancel()
		if s.runProbeGuest(pctx, h, userID, agentID, vm, endpoint, token, time.Time{}) {
			s.maybeGreet(pctx, userID, agentID)
		}
	}()
}

func (s *Server) beginProbe(agentID string) {
	s.probeMu.Lock()
	if s.probing == nil {
		s.probing = map[string]int{}
	}
	s.probing[agentID]++
	s.probeMu.Unlock()
}

func (s *Server) endProbe(agentID string) {
	s.probeMu.Lock()
	if s.probing[agentID] > 1 {
		s.probing[agentID]--
	} else {
		delete(s.probing, agentID)
	}
	if s.probeNext == nil {
		s.probeNext = map[string]time.Time{}
	}
	s.probeNext[agentID] = time.Now().Add(5 * time.Second)
	s.probeMu.Unlock()
}

// waitRunningGuest polls until the live machine is running and has an agent token.
// Bootstrap often lands while the row still says creating. A short wait lets
// FinishVM commit before the probe is abandoned.
func (s *Server) waitRunningGuest(ctx context.Context, userID, agentID string, limit time.Duration) (store.VM, string, string, bool) {
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		vm, err := s.store.LiveVM(ctx, userID, agentID)
		if err == nil && vm.State == "running" && vm.MicroVMID != "" && vm.MicroVMID != "pending" {
			endpoint, token, credErr := s.store.VMCredentials(ctx, userID, agentID)
			if credErr == nil && endpoint != "" && token != "" {
				return vm, endpoint, token, true
			}
		}
		select {
		case <-ctx.Done():
			return store.VM{}, "", "", false
		case <-deadline.C:
			return store.VM{}, "", "", false
		case <-tick.C:
		}
	}
}

// probeGuest records guest ready when health succeeds.
// A 401 is retried. The guest installs the agent token after the bootstrap
// response, and the edge probe does not retry 401 on its own. Any other
// probe error stops and is logged so boot failures are visible.
func (s *Server) probeGuest(ctx context.Context, h host.AgentHost, userID, agentID string, vm store.VM, endpoint, token string, started time.Time) bool {
	if h == nil || endpoint == "" || token == "" {
		return false
	}
	s.beginProbe(agentID)
	defer s.endProbe(agentID)
	return s.runProbeGuest(ctx, h, userID, agentID, vm, endpoint, token, started)
}

func (s *Server) runProbeGuest(ctx context.Context, h host.AgentHost, userID, agentID string, vm store.VM, endpoint, token string, started time.Time) bool {
	var lastErr error
	for attempt := 0; attempt < 20; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(250 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return false
			case <-timer.C:
			}
		}
		err := h.Probe(ctx, endpoint, token)
		if err == nil {
			d := time.Duration(0)
			if !started.IsZero() {
				d = time.Since(started)
			} else if t, perr := time.Parse(time.RFC3339, vm.CreatedRunning); perr == nil && !t.IsZero() {
				d = time.Since(t)
			}
			if d < 0 {
				d = 0
			}
			s.noteGuestReady(ctx, userID, agentID, vm.MicroVMID, d)
			return true
		}
		lastErr = err
		if ctx.Err() != nil || !probeUnauthorized(err) {
			break
		}
	}
	if lastErr != nil && !errors.Is(ctx.Err(), context.Canceled) {
		s.logger().Warn("guest probe failed",
			"agent_id", agentID,
			"vm_id", vm.ID,
			"microvm_id", vm.MicroVMID,
			"reason", probeErrReason(lastErr),
		)
	}
	return false
}

func probeUnauthorized(err error) bool {
	return err != nil && err.Error() == "probe status 401"
}

func probeErrReason(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	msg := err.Error()
	if strings.HasPrefix(msg, "probe status ") {
		return "status_" + strings.TrimSpace(strings.TrimPrefix(msg, "probe status "))
	}
	if strings.HasPrefix(msg, "probe ") {
		return strings.ReplaceAll(strings.TrimSpace(strings.TrimPrefix(msg, "probe ")), " ", "_")
	}
	if strings.Contains(msg, "invalid") {
		return "invalid_endpoint"
	}
	return "edge"
}

func (s *Server) noteVM(ctx context.Context, userID, agentID, microID, kind string, d time.Duration) {
	if d < 0 {
		d = 0
	}
	rowID := ""
	if vm, err := s.store.LiveVM(ctx, userID, agentID); err == nil {
		rowID = vm.ID
		if microID == "" {
			microID = vm.MicroVMID
		}
		_ = s.store.AddVMEvent(ctx, userID, agentID, kind, d)
	}
	s.logger().Info("vm",
		"event", kind,
		"agent_id", agentID,
		"vm_id", rowID,
		"microvm_id", microID,
		"duration_ms", d.Milliseconds(),
	)
}

// RunReconciler polls the machine list for rows this database still calls
// running. It never wakes a guest and it never calls a guest. Errors back
// off and are logged once per error kind.
func (s *Server) RunReconciler(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = time.Minute
	}
	s.mu.Lock()
	s.recEvery = every
	s.mu.Unlock()
	go s.reconcileLoop(ctx, every)
}

func (s *Server) reconcileLoop(ctx context.Context, every time.Duration) {
	delay := every
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		err := s.reconcileOnce(ctx)
		if err != nil {
			delay = s.noteReconcileErr(every, err)
			continue
		}
		s.clearReconcileErr()
		delay = every
	}
}

func (s *Server) noteReconcileErr(every time.Duration, err error) time.Duration {
	kind := reconcileKind(err)
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if kind != s.recKind {
		s.logger().Warn("machine reconcile", "err_kind", kind)
		s.recKind = kind
	}
	if s.recDelay < every {
		s.recDelay = every
	}
	s.recDelay *= 2
	if s.recDelay > reconcileMax {
		s.recDelay = reconcileMax
	}
	return s.recDelay
}

func (s *Server) clearReconcileErr() {
	s.recMu.Lock()
	s.recKind = ""
	s.recDelay = 0
	s.recMu.Unlock()
}

func reconcileKind(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	const mark = "status "
	if i := strings.Index(msg, mark); i >= 0 {
		rest := msg[i+len(mark):]
		j := 0
		for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
			j++
		}
		if j > 0 {
			return "http_" + rest[:j]
		}
	}
	if strings.Contains(msg, "timeout") || strings.Contains(msg, "connection refused") || strings.Contains(msg, "no such host") || strings.Contains(msg, "network is unreachable") {
		return "network"
	}
	return "other"
}

// reconcileOnce copies a paused list result onto rows that still say running.
// One list call covers every row. It does not call Status, Wake, or the guest.
func (s *Server) reconcileOnce(ctx context.Context) error {
	bindings := s.allHosts()
	if len(bindings) == 0 {
		return nil
	}
	rows, err := s.store.RunningVMs(ctx)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	defaultKind := s.defaultHostKind()
	byKind := map[string][]store.VM{}
	for _, row := range rows {
		kind := row.HostKind
		if kind == "" {
			kind = defaultKind
		}
		byKind[kind] = append(byKind[kind], row)
	}
	var firstErr error
	for _, b := range bindings {
		kindRows := byKind[b.kind]
		if len(kindRows) == 0 {
			continue
		}
		lister, ok := b.host.(interface {
			List(context.Context) ([]host.Machine, error)
		})
		if !ok || b.host == nil {
			continue
		}
		listed, err := lister.List(ctx)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		byID := map[string]host.Machine{}
		for _, vm := range listed {
			if vm.ID != "" {
				byID[vm.ID] = vm
			}
		}
		for _, row := range kindRows {
			got, ok := byID[row.MicroVMID]
			if !ok || got.State != "paused" {
				continue
			}
			changed, err := s.store.MarkPausedIfUnchanged(ctx, row.UserID, row.AgentID, row.MicroVMID, row.StateGen, got.Endpoint)
			if err != nil {
				return err
			}
			if changed {
				s.noteVM(ctx, row.UserID, row.AgentID, row.MicroVMID, store.EventPauseObserved, 0)
			}
		}
	}
	if firstErr != nil {
		return firstErr
	}
	for _, row := range rows {
		s.maybeGreet(ctx, row.UserID, row.AgentID)
	}
	return nil
}

// reconcileDelayForTest reports the current backoff. Tests use it.
func (s *Server) reconcileDelayForTest() time.Duration {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	return s.recDelay
}
