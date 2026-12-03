package web

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"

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
