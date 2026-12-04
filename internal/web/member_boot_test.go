package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/store"
)

// unauthorizedOnce fails the first health probe with the status castlet
// returns before it has stored the agent token, then succeeds.
type unauthorizedOnce struct {
	*host.Fake
	mu     sync.Mutex
	probes int
}

func (u *unauthorizedOnce) Probe(ctx context.Context, endpoint, token string) error {
	u.mu.Lock()
	u.probes++
	n := u.probes
	u.mu.Unlock()
	if n == 1 {
		return fmt.Errorf("probe status %d", http.StatusUnauthorized)
	}
	return u.Fake.Probe(ctx, endpoint, token)
}

func (u *unauthorizedOnce) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.probes
}

// A member can chat with a bot the owner already started, because that
// handshake finished under the owner. A bot the member creates has its own
// machine. The guest answers 401 until it stores the token from the
// bootstrap response. That first 401 must not leave the chat on Starting.
func TestMemberBootRetriesUnauthorizedProbe(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	owner, _ := h.account("owner-member-boot@example.com", "Scott Miller", "correct-horse-1")
	member := acceptMember(t, h, owner, "pip-member-boot@example.com", "Pip Lane", "correct-horse-1")
	sec, err := h.st.SystemSection(ctx, member.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, _, err := h.st.CreateAgent(ctx, member.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Notebook", Title: "Notes", Status: "draft",
	})
	if err != nil {
		t.Fatal(err)
	}
	fake := host.NewFake()
	gate := &unauthorizedOnce{Fake: fake}
	h.srv.SetHost(gate, "example.invalid/castbot-runtime:member", "https://castbot.example")
	if _, err := h.st.BeginVM(ctx, member.ID, agent.ID, host.MachineName(agent.Name, agent.ID), "example.invalid/castbot-runtime:member"); err != nil {
		t.Fatal(err)
	}
	if err := h.st.FinishVM(ctx, member.ID, agent.ID, "vm-member", "https://vm.example", "running", ""); err != nil {
		t.Fatal(err)
	}
	plain, err := h.st.IssueBootstrap(ctx, member.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	code, _, _ := h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/bootstrap", "", "203.0.113.77:9", map[string]string{
		"Authorization": "Bearer " + plain,
	})
	if code != http.StatusOK {
		t.Fatalf("bootstrap %d", code)
	}
	waitKinds(t, h, agent, store.EventGuestReady)
	if gate.count() < 2 {
		t.Fatalf("probes %d", gate.count())
	}
	if _, err := h.st.ListVMEvents(ctx, owner.ID, agent.ID); err != store.ErrNotFound {
		t.Fatalf("owner events %v", err)
	}
	endpoint, token, err := h.st.VMCredentials(ctx, member.ID, agent.ID)
	if err != nil || endpoint == "" || token == "" {
		t.Fatal("member machine has no agent token")
	}
}

// statusThenOK fails the first probes with one status, then succeeds.
type statusThenOK struct {
	*host.Fake
	mu     sync.Mutex
	probes int
	fails  int
	code   int
}

func (u *statusThenOK) Probe(ctx context.Context, endpoint, token string) error {
	u.mu.Lock()
	u.probes++
	n := u.probes
	fails := u.fails
	code := u.code
	u.mu.Unlock()
	if n <= fails {
		return fmt.Errorf("probe status %d", code)
	}
	return u.Fake.Probe(ctx, endpoint, token)
}

func (u *statusThenOK) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.probes
}

func bootProbeFixture(t *testing.T, email, name string) (*harness, store.User, string, store.Agent, *host.Fake) {
	t.Helper()
	h := newHarness(t)
	ctx := context.Background()
	user, secret := h.account(email, "Ada Lovelace", "correct-horse-1")
	sec, err := h.st.SystemSection(ctx, user.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, _, err := h.st.CreateAgent(ctx, user.ID, store.AgentInput{
		SectionID: sec.ID, Name: name, Title: "Helper", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.PutBundle(ctx, user.ID, agent.ID, "1", "name: "+name+"\n", "Be concise.\n"); err != nil {
		t.Fatal(err)
	}
	fake := host.NewFake()
	if _, err := h.st.BeginVM(ctx, user.ID, agent.ID, host.MachineName(agent.Name, agent.ID), "example.invalid/castbot-runtime:boot"); err != nil {
		t.Fatal(err)
	}
	if err := h.st.FinishVM(ctx, user.ID, agent.ID, "vm-"+name, "https://vm.example", "running", ""); err != nil {
		t.Fatal(err)
	}
	plain, err := h.st.IssueBootstrap(ctx, user.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	next, err := h.st.ExchangeBootstrap(ctx, agent.ID, plain)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.PlaceVMToken(ctx, agent.ID, next); err != nil {
		t.Fatal(err)
	}
	return h, user, secret, agent, fake
}

func TestProbeGuestRetriesPastEightUnauthorized(t *testing.T) {
	h, user, _, agent, fake := bootProbeFixture(t, "boot-401@example.com", "Iron")
	gate := &statusThenOK{Fake: fake, fails: 9, code: http.StatusUnauthorized}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	vm, err := h.st.LiveVM(ctx, user.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, token, err := h.st.VMCredentials(ctx, user.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.srv.probeGuest(ctx, gate, user.ID, agent.ID, vm, endpoint, token, time.Now())
	waitKinds(t, h, agent, store.EventGuestReady)
	if gate.count() < 10 {
		t.Fatalf("probes %d", gate.count())
	}
}

func TestProbeGuestRetriesGatewayStatus(t *testing.T) {
	h, user, _, agent, fake := bootProbeFixture(t, "boot-500@example.com", "Iron")
	gate := &statusThenOK{Fake: fake, fails: 1, code: http.StatusInternalServerError}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	vm, err := h.st.LiveVM(ctx, user.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, token, err := h.st.VMCredentials(ctx, user.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.srv.probeGuest(ctx, gate, user.ID, agent.ID, vm, endpoint, token, time.Now())
	waitKinds(t, h, agent, store.EventGuestReady)
	if gate.count() < 2 {
		t.Fatalf("probes %d", gate.count())
	}
}

func TestBootPollRecoversARunningMachine(t *testing.T) {
	h, user, secret, agent, fake := bootProbeFixture(t, "boot-recover@example.com", "Iron")
	ctx := context.Background()
	th, err := h.st.DMThread(ctx, user.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateOriginMessage(ctx, user.ID, th.ID, "system", agent.ID, "You created Iron.", "created"); err != nil {
		t.Fatal(err)
	}
	h.srv.SetHost(fake, "example.invalid/castbot-runtime:boot", "https://castbot.example")
	h.srv.SetBootBudget(200 * time.Millisecond)
	vm, err := h.st.LiveVM(ctx, user.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	start, err := time.Parse(time.RFC3339, vm.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	// Past the recover window. A refresh still asks, and a healthy answer
	// brings the chat up without Try again.
	h.st.SetNow(func() time.Time { return start.Add(time.Hour) })
	ip := "203.0.113.80:9"
	h.login("boot-recover@example.com", "correct-horse-1", secret, ip, false)
	code, body, hdr := h.do(http.MethodGet, "/agents/"+agent.ID+"/boot", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("boot %d", code)
	}
	if hdr.Get("HX-Redirect") != "/agents/"+agent.ID {
		t.Fatalf("redirect %q\n%s", hdr.Get("HX-Redirect"), body)
	}
	if !strings.Contains(body, "Iron is up.") {
		t.Fatalf("card\n%s", body)
	}
	events, err := h.st.ListVMEvents(ctx, user.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, ev := range events {
		if ev.Kind == store.EventGuestReady {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("guest ready %d", n)
	}
}

func TestBootPollLeavesAPausedMachine(t *testing.T) {
	h, user, secret, agent, fake := bootProbeFixture(t, "boot-paused@example.com", "Iron")
	ctx := context.Background()
	if err := h.st.FinishVM(ctx, user.ID, agent.ID, "vm-Iron", "https://vm.example", "paused", ""); err != nil {
		t.Fatal(err)
	}
	th, err := h.st.DMThread(ctx, user.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateOriginMessage(ctx, user.ID, th.ID, "system", agent.ID, "You created Iron.", "created"); err != nil {
		t.Fatal(err)
	}
	h.srv.SetHost(fake, "example.invalid/castbot-runtime:boot", "https://castbot.example")
	ip := "203.0.113.81:9"
	h.login("boot-paused@example.com", "correct-horse-1", secret, ip, false)
	code, body, _ := h.do(http.MethodGet, "/agents/"+agent.ID+"/boot", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, "Iron is starting up") {
		t.Fatalf("boot %d\n%s", code, body)
	}
	if callCount(fake, "probe") != 0 || wakeCount(fake) != 0 {
		t.Fatalf("probe %d wake %d", callCount(fake, "probe"), wakeCount(fake))
	}
}

// stopProbe answers as if the edge check already used up its own deadline.
// The startup loop must not spin on that.
type stopProbe struct {
	*host.Fake
	mu sync.Mutex
	n  int
}

func (p *stopProbe) Probe(context.Context, string, string) error {
	p.mu.Lock()
	p.n++
	p.mu.Unlock()
	return context.DeadlineExceeded
}

func (p *stopProbe) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.n
}

func TestBootCardKeepsPollingARunningMachine(t *testing.T) {
	h, user, secret, agent, fake := bootProbeFixture(t, "boot-poll@example.com", "Iron")
	ctx := context.Background()
	th, err := h.st.DMThread(ctx, user.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateOriginMessage(ctx, user.ID, th.ID, "system", agent.ID, "You created Iron.", "created"); err != nil {
		t.Fatal(err)
	}
	gate := &stopProbe{Fake: fake}
	h.srv.SetHost(gate, "example.invalid/castbot-runtime:boot", "https://castbot.example")
	h.srv.SetBootBudget(time.Minute)
	vm, err := h.st.LiveVM(ctx, user.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	start, err := time.Parse(time.RFC3339, vm.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	h.st.SetNow(func() time.Time { return start.Add(90 * time.Second) })
	ip := "203.0.113.82:9"
	h.login("boot-poll@example.com", "correct-horse-1", secret, ip, false)
	code, body, _ := h.do(http.MethodGet, "/agents/"+agent.ID+"/boot", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, "did not start") || !strings.Contains(body, "4 minutes") || !strings.Contains(body, `hx-trigger="every 2s"`) {
		t.Fatalf("still polling %d\n%s", code, body)
	}
	if gate.count() != 1 || wakeCount(fake) != 0 {
		t.Fatalf("probe %d wake %d", gate.count(), wakeCount(fake))
	}
	h.st.SetNow(func() time.Time { return start.Add(3 * time.Minute) })
	code, body, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"/boot", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, "did not start") || strings.Contains(body, `hx-trigger="every 2s"`) {
		t.Fatalf("stopped %d\n%s", code, body)
	}
	if gate.count() != 2 || wakeCount(fake) != 0 {
		t.Fatalf("late probe %d wake %d", gate.count(), wakeCount(fake))
	}
}
