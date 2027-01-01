package web

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/store"
)

type failThenReadyHost struct {
	*host.Fake
	mu      sync.Mutex
	fail    bool
	failErr error
	probes  int
}

func (f *failThenReadyHost) Probe(ctx context.Context, endpoint, token string) error {
	f.mu.Lock()
	f.probes++
	shouldFail := f.fail
	err := f.failErr
	f.mu.Unlock()
	if shouldFail {
		return err
	}
	return f.Fake.Probe(ctx, endpoint, token)
}

func (f *failThenReadyHost) setFail(v bool) {
	f.mu.Lock()
	f.fail = v
	f.mu.Unlock()
}

func TestReplaceClearsStuckBootAndGreets(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	user, secret := h.account("replace-boot@example.com", "Alex Rivera", "correct-horse-1")
	ip := "203.0.113.241:9"
	h.login("replace-boot@example.com", "correct-horse-1", secret, ip, false)
	sec, err := h.st.SystemSection(ctx, user.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, thread, err := h.st.CreateAgent(ctx, user.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Scout", Title: "SRE", Description: "Watch production services.", Status: "ready", PendingGreet: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.PutBundle(ctx, user.ID, agent.ID, "v1", "name: Scout\n", "Watch production services.\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateOriginMessage(ctx, user.ID, thread.ID, "system", agent.ID, "You created Scout.", "created"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateOriginMessage(ctx, user.ID, thread.ID, "user", user.ID, "Start with checking alerts.", "waiting"); err != nil {
		t.Fatal(err)
	}
	fake := host.NewFake()
	h.srv.SetHost(fake, "example.invalid/castbot-runtime:v2", "https://castbot.example")
	h.srv.SetDataDir(t.TempDir())

	// Seed an initial running VM that never recorded guest_ready.
	oldVM, err := h.st.BeginVM(ctx, user.ID, agent.ID, host.MachineName(agent.Name, agent.ID), "example.invalid/castbot-runtime:v1")
	if err != nil {
		t.Fatal(err)
	}
	oldCreated, err := fake.Create(ctx, host.CreateSpec{
		Name: oldVM.Name, AgentID: agent.ID, Image: "example.invalid/castbot-runtime:v1",
		Region: host.DefaultRegion, CPU: 1, MemoryMiB: 2048, HTTPPort: host.DefaultHTTPPort,
		ControlURL: "https://castbot.example", Bootstrap: "boot-old",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.FinishVM(ctx, user.ID, agent.ID, oldCreated.ID, oldCreated.Endpoint, "running", ""); err != nil {
		t.Fatal(err)
	}
	oldBoot, err := h.st.IssueBootstrap(ctx, user.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	oldTok, err := h.st.ExchangeBootstrap(ctx, agent.ID, oldBoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.PlaceVMToken(ctx, agent.ID, oldTok); err != nil {
		t.Fatal(err)
	}
	// Replace needs the guest to answer health with the staged token when the new VM boots.
	fake.OnCreate = func(spec host.CreateSpec) {
		tok, err := h.st.ExchangeBootstrap(context.Background(), spec.AgentID, spec.Bootstrap)
		if err != nil {
			return
		}
		_, _ = h.st.PlaceVMToken(context.Background(), spec.AgentID, tok)
	}
	fake.HealthVersion = "v1"

	// Before replace, the agent is stuck holding for greet because guest_ready is missing.
	if !h.srv.holdingForGreet(ctx, user.ID, agent.ID) {
		t.Fatal("expected holdingForGreet before replace")
	}

	code, _, _ := h.do(http.MethodPost, "/agents/"+agent.ID+"/machine/replace", h.form(url.Values{}), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("replace %d", code)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		row, rerr := h.st.LatestReplacement(ctx, user.ID, agent.ID)
		greeted, _ := h.st.AgentGreeted(ctx, user.ID, agent.ID)
		if rerr == nil && row.State == "succeeded" && greeted != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	row, err := h.st.LatestReplacement(ctx, user.ID, agent.ID)
	if err != nil || row.State != "succeeded" {
		t.Fatalf("replacement %+v %v", row, err)
	}
	greeted, err := h.st.AgentGreeted(ctx, user.ID, agent.ID)
	if err != nil || greeted == "" {
		t.Fatalf("agent was not greeted after replace: %q %v", greeted, err)
	}
	if h.srv.holdingForGreet(ctx, user.ID, agent.ID) {
		t.Fatal("still holding for greet after replace")
	}
	waitKinds(t, h, agent, store.EventGuestReady)
}

func TestBootHealthyAllowsPausedSwitchedVM(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	user, _ := h.account("paused-boot@example.com", "Alex Rivera", "correct-horse-1")
	sec, err := h.st.SystemSection(ctx, user.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, _, err := h.st.CreateAgent(ctx, user.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Scout", Title: "SRE", Status: "paused",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.PutBundle(ctx, user.ID, agent.ID, "v1", "name: Scout\n", "Watch alerts.\n"); err != nil {
		t.Fatal(err)
	}
	vm, err := h.st.BeginVM(ctx, user.ID, agent.ID, host.MachineName(agent.Name, agent.ID), "example.invalid/castbot-runtime:v1")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.FinishVM(ctx, user.ID, agent.ID, "vm-paused", "https://vm.example", "paused", ""); err != nil {
		t.Fatal(err)
	}
	// Without guest_ready or replace_switched, paused is not healthy.
	if h.srv.bootHealthy(ctx, user.ID, agent.ID) {
		t.Fatal("paused VM without readiness event should not be bootHealthy")
	}
	if err := h.st.AddVMEventFor(ctx, user.ID, agent.ID, vm.ID, store.EventReplaceSwitch, 0); err != nil {
		t.Fatal(err)
	}
	if !h.srv.bootHealthy(ctx, user.ID, agent.ID) {
		t.Fatal("paused VM with replace_switched should be bootHealthy")
	}
}

func TestBootPollRecoversAfterInitialProbeFailureAndLogsWarn(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	var logBuf bytes.Buffer
	h.srv.SetLogger(slog.New(slog.NewJSONHandler(&logBuf, nil)))

	user, secret := h.account("probe-recover@example.com", "Alex Rivera", "correct-horse-1")
	ip := "203.0.113.242:9"
	h.login("probe-recover@example.com", "correct-horse-1", secret, ip, false)
	sec, err := h.st.SystemSection(ctx, user.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, thread, err := h.st.CreateAgent(ctx, user.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Scout", Title: "SRE", Description: "Watch alerts.", Status: "ready", PendingGreet: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.PutBundle(ctx, user.ID, agent.ID, "v1", "name: Scout\n", "Watch alerts.\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateOriginMessage(ctx, user.ID, thread.ID, "system", agent.ID, "You created Scout.", "created"); err != nil {
		t.Fatal(err)
	}
	flaky := &failThenReadyHost{
		Fake:    host.NewFake(),
		fail:    true,
		failErr: errors.New("probe status 530"),
	}
	h.srv.SetHost(flaky, "example.invalid/castbot-runtime:v1", "https://castbot.example")
	vm, err := h.st.BeginVM(ctx, user.ID, agent.ID, host.MachineName(agent.Name, agent.ID), "example.invalid/castbot-runtime:v1")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.FinishVM(ctx, user.ID, agent.ID, "vm-flaky", "https://vm.example", "running", ""); err != nil {
		t.Fatal(err)
	}
	bootTok, err := h.st.IssueBootstrap(ctx, user.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	agentTok, err := h.st.ExchangeBootstrap(ctx, agent.ID, bootTok)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.PlaceVMToken(ctx, agent.ID, agentTok); err != nil {
		t.Fatal(err)
	}

	// Simulate an initial probe failure and verify structured warning log without token leak.
	if ok := h.srv.probeGuest(ctx, flaky, user.ID, agent.ID, vm, "https://vm.example", agentTok, time.Now()); ok {
		t.Fatal("probe unexpectedly succeeded")
	}
	logged := logBuf.String()
	if !strings.Contains(logged, `"msg":"guest probe failed"`) || !strings.Contains(logged, `"reason":"status_530"`) {
		t.Fatalf("missing structured probe warning: %s", logged)
	}
	if strings.Contains(logged, agentTok) || strings.Contains(logged, "https://vm.example") {
		t.Fatalf("probe log leaked sensitive data: %s", logged)
	}

	// Reset cooldown so the next /boot poll triggers ensureBootProbe immediately.
	h.srv.probeMu.Lock()
	delete(h.srv.probeNext, agent.ID)
	h.srv.probeMu.Unlock()
	flaky.setFail(false)

	code, _, _ := h.do(http.MethodGet, "/agents/"+agent.ID+"/boot", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("boot poll %d", code)
	}
	waitKinds(t, h, agent, store.EventGuestReady)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if greeted, _ := h.st.AgentGreeted(ctx, user.ID, agent.ID); greeted != "" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("agent was not greeted after boot poll recovery probe")
}
