package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/store"
)

func setupMixedHosts(t *testing.T, ip string) (*harness, *host.Fake, *dockerMetaFake, store.User) {
	t.Helper()
	h := newHarness(t)
	h.srv.SetDevEcho(false)
	microFake := host.NewFake()
	dockerFake := newDockerMetaFake()
	h.srv.SetPublicURL("https://castbot.example")
	h.srv.AddHost(microFake, "example.invalid/castbot-runtime:v1", "https://castbot.example")
	h.srv.AddHost(dockerFake, "example.invalid/castbot-runtime:v1", "https://host.docker.internal:8443")
	h.srv.SetDefaultHostKind(store.HostKindMicroVM)

	user, sess := h.account("mixed@example.com", "Alex Rivera", "correct-horse-1")
	addModelKey(t, h, user.ID)
	h.login("mixed@example.com", "correct-horse-1", sess, ip, false)
	return h, microFake, dockerFake, user
}

func TestMixedHostsAdvancedCreateAndLifecycle(t *testing.T) {
	ip := "203.0.113.180:9"
	h, microFake, dockerFake, user := setupMixedHosts(t, ip)
	ctx := context.Background()

	// 1. Advanced form renders host choices, MicroVM sizes, and Docker resource inputs.
	code, body, _ := h.do(http.MethodGet, "/new-agent?advanced=1", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("advanced form status %d", code)
	}
	for _, want := range []string{
		`name="host_kind"`,
		`value="microvm"`,
		`value="docker"`,
		`MicroVM (DigitalOcean)`,
		`Docker container (this server)`,
		`data-host-panel="microvm"`,
		`data-host-panel="docker"`,
		`Docker host: 4 vCPU / 8 GiB.`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("advanced form missing %q", want)
		}
	}

	sec, err := h.st.SystemSection(ctx, user.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	model := defaultModelID()

	// 2. Create a MicroVM agent via Advanced form (Medium 2:4096).
	microVals := url.Values{
		"form":         {"agent"},
		"confirm":      {"advanced"},
		"name":         {"CloudBot"},
		"title":        {"Cloud helper"},
		"section":      {sec.ID},
		"model":        {model},
		"instructions": {"Run on DigitalOcean MicroVM."},
		"host_kind":    {"microvm"},
		"size":         {"2:4096"},
		"idle":         {"900"},
	}
	code, _, hdr := h.do(http.MethodPost, "/new-agent", h.form(microVals), ip, nil)
	if code != http.StatusSeeOther || !strings.HasPrefix(hdr.Get("Location"), "/agents/") {
		t.Fatalf("create microvm status %d loc=%q", code, hdr.Get("Location"))
	}
	microID := strings.TrimPrefix(hdr.Get("Location"), "/agents/")

	// 3. Create a Docker agent via Advanced form with blank CPU/memory (Shared host)
	// even if a MicroVM size radio value is also posted (no-JS fallback).
	dockerVals := url.Values{
		"form":         {"agent"},
		"confirm":      {"advanced"},
		"name":         {"LocalBot"},
		"title":        {"Control plane helper"},
		"section":      {sec.ID},
		"model":        {model},
		"instructions": {"Run in local Docker container."},
		"host_kind":    {"docker"},
		"size":         {"1:2048"},
		"cpu":          {""},
		"memory_gib":   {""},
		"idle":         {"300"},
	}
	code, _, hdr = h.do(http.MethodPost, "/new-agent", h.form(dockerVals), ip, nil)
	if code != http.StatusSeeOther || !strings.HasPrefix(hdr.Get("Location"), "/agents/") {
		t.Fatalf("create docker status %d loc=%q", code, hdr.Get("Location"))
	}
	dockerID := strings.TrimPrefix(hdr.Get("Location"), "/agents/")

	microAgent, err := h.st.GetAgent(ctx, user.ID, microID)
	if err != nil {
		t.Fatal(err)
	}
	dockerAgent, err := h.st.GetAgent(ctx, user.ID, dockerID)
	if err != nil {
		t.Fatal(err)
	}
	if microAgent.HostKind != store.HostKindMicroVM || microAgent.Size != "2:4096" {
		t.Fatalf("micro agent = %+v", microAgent)
	}
	if dockerAgent.HostKind != store.HostKindDocker || dockerAgent.Size != host.UnlimitedSize {
		t.Fatalf("docker agent = %+v", dockerAgent)
	}

	waitMachine(t, h, microAgent, ip, "Pause")
	waitMachine(t, h, dockerAgent, ip, "Pause")

	if len(microFake.Creates) != 1 || microFake.Creates[0].AgentID != microAgent.ID {
		t.Fatalf("microFake creates = %+v", microFake.Creates)
	}
	if microFake.Creates[0].ControlURL != "https://castbot.example" || microFake.Creates[0].CPU != 2 || microFake.Creates[0].MemoryMiB != 4096 {
		t.Fatalf("microFake spec = %+v", microFake.Creates[0])
	}
	if len(dockerFake.Creates) != 1 || dockerFake.Creates[0].AgentID != dockerAgent.ID {
		t.Fatalf("dockerFake creates = %+v", dockerFake.Creates)
	}
	if dockerFake.Creates[0].ControlURL != "https://host.docker.internal:8443" || !dockerFake.Creates[0].CPUUnlimited || !dockerFake.Creates[0].MemoryUnlimited {
		t.Fatalf("dockerFake spec = %+v", dockerFake.Creates[0])
	}

	// 4. Machine panels reflect each agent's own host backend!
	code, microPanel, _ := h.do(http.MethodGet, "/agents/"+microAgent.ID+"?panel=machine", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("micro panel %d", code)
	}
	if !strings.Contains(microPanel, "MicroVM (mkc1)") || !strings.Contains(microPanel, "Upgrade to Large") || !strings.Contains(microPanel, "An estimate, not a bill.") {
		t.Fatalf("micro panel missing expected MicroVM UI:\n%s", microPanel)
	}
	if strings.Contains(microPanel, `id="docker-resources"`) {
		t.Fatalf("micro panel unexpectedly rendered Docker resource limits")
	}

	code, dockerPanel, _ := h.do(http.MethodGet, "/agents/"+dockerAgent.ID+"?panel=machine", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("docker panel %d", code)
	}
	if !strings.Contains(dockerPanel, "Docker (4 vCPU / 8 GiB)") || !strings.Contains(dockerPanel, `id="docker-resources"`) || !strings.Contains(dockerPanel, "State from Docker.") {
		t.Fatalf("docker panel missing expected Docker UI:\n%s", dockerPanel)
	}
	if strings.Contains(dockerPanel, "An estimate, not a bill.") || strings.Contains(dockerPanel, "Upgrade to Large") {
		t.Fatalf("docker panel unexpectedly rendered MicroVM pricing/upgrade")
	}

	// 5. Pause and wake route strictly to each agent's own host.
	code, _, _ = h.do(http.MethodPost, "/agents/"+dockerAgent.ID+"/machine/pause", h.form(nil), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("pause docker %d", code)
	}
	microCalls, _ := microFake.Snapshot()
	dockerCalls, _ := dockerFake.Snapshot()
	if containsCall(microCalls, "pause") {
		t.Fatalf("pausing docker agent hit microFake: %v", microCalls)
	}
	if !containsCall(dockerCalls, "pause") {
		t.Fatalf("pausing docker agent did not hit dockerFake: %v", dockerCalls)
	}

	// 6. In-place resize works on the Docker agent and hits only dockerFake.
	code, _, _ = h.do(http.MethodPost, "/agents/"+dockerAgent.ID+"/machine/resize", h.form(url.Values{
		"cpu":        {"2"},
		"memory_gib": {"4"},
	}), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("resize docker %d", code)
	}
	if dockerFake.resizeHits != 1 || dockerFake.lastCPU != 2 || dockerFake.lastMem != 4096 {
		t.Fatalf("dockerFake resize hits=%d cpu=%d mem=%d", dockerFake.resizeHits, dockerFake.lastCPU, dockerFake.lastMem)
	}

	// 7. Reconciler checks each running VM against its own host.
	code, _, _ = h.do(http.MethodPost, "/agents/"+dockerAgent.ID+"/machine/wake", h.form(nil), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("wake docker %d", code)
	}
	microVM, _ := h.st.LiveVM(ctx, user.ID, microAgent.ID)
	dockerVM, _ := h.st.LiveVM(ctx, user.ID, dockerAgent.ID)
	microFake.SetMachineState(microVM.MicroVMID, "paused")
	dockerFake.SetMachineState(dockerVM.MicroVMID, "paused")

	if err := h.srv.reconcileOnce(ctx); err != nil {
		t.Fatalf("reconcileOnce: %v", err)
	}
	microAfter, _ := h.st.LiveVM(ctx, user.ID, microAgent.ID)
	dockerAfter, _ := h.st.LiveVM(ctx, user.ID, dockerAgent.ID)
	if microAfter.State != "paused" || dockerAfter.State != "paused" {
		t.Fatalf("reconcile did not observe paused states: micro=%q docker=%q", microAfter.State, dockerAfter.State)
	}

	// 8. Settings page reports both hosts and only bills MicroVM agents.
	h.st.SetNow(func() time.Time { return time.Now().UTC().Add(time.Hour) })
	code, settingsBody, _ := h.do(http.MethodGet, "/settings", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("settings status %d", code)
	}
	if !strings.Contains(settingsBody, "DigitalOcean MicroVMs + Docker (this host)") {
		t.Fatalf("settings missing dual host summary:\n%s", settingsBody)
	}
	if !strings.Contains(settingsBody, "CloudBot") {
		t.Fatalf("settings missing MicroVM usage line for CloudBot")
	}

	// 9. Authorization isolation: another user cannot act on or create/resize user's agents.
	ip2 := "203.0.113.181:9"
	_, sess2 := h.account("bob@example.com", "Bob", "correct-horse-2")
	h.login("bob@example.com", "correct-horse-2", sess2, ip2, false)
	for _, tc := range []struct {
		method, path string
		vals         url.Values
	}{
		{http.MethodPost, "/agents/" + dockerAgent.ID + "/machine/pause", nil},
		{http.MethodPost, "/agents/" + dockerAgent.ID + "/machine/wake", nil},
		{http.MethodPost, "/agents/" + dockerAgent.ID + "/machine/resize", url.Values{"cpu": {"1"}, "memory_gib": {"2"}}},
		{http.MethodPost, "/agents/" + microAgent.ID + "/machine/pause", nil},
	} {
		c, _, _ := h.do(tc.method, tc.path, h.form(tc.vals), ip2, nil)
		if c != http.StatusNotFound {
			t.Fatalf("cross-user %s %s returned %d, want 404", tc.method, tc.path, c)
		}
	}
}

func TestSetupCardEditCanPickDockerOnMixedHost(t *testing.T) {
	ip := "203.0.113.182:9"
	h, microFake, dockerFake, user := setupMixedHosts(t, ip)
	h.srv.SetDescribe(&countDescribe{})

	code, _, _ := h.do(http.MethodPost, "/new-agent/describe", h.form(url.Values{
		"body": {"Make an agent called Scout that checks docs."},
	}), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("describe status %d", code)
	}
	code, _, _ = h.do(http.MethodPost, "/new-agent/edit", h.form(nil), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("edit status %d", code)
	}
	code, body, _ := h.do(http.MethodGet, "/new-agent", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, `name="host_kind"`) {
		t.Fatalf("setup card edit missing host_kind picker: %d", code)
	}

	code, _, _ = h.do(http.MethodPost, "/new-agent/save", h.form(url.Values{
		"name":         {"Scout"},
		"job":          {"Check docs"},
		"instructions": {"Check docs for broken links."},
		"model":        {defaultModelID()},
		"host_kind":    {"docker"},
		"cpu":          {"2"},
		"memory_gib":   {"3"},
		"idle":         {"900"},
	}), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("save setup card status %d", code)
	}
	code, cardBody, _ := h.do(http.MethodGet, "/new-agent", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(cardBody, "Docker container (this server)") {
		t.Fatalf("saved setup card missing Docker host label:\n%s", cardBody)
	}

	code, _, hdr := h.do(http.MethodPost, "/new-agent/create", h.form(url.Values{"confirm": {"card"}}), ip, nil)
	if code != http.StatusSeeOther || !strings.HasPrefix(hdr.Get("Location"), "/agents/") {
		t.Fatalf("confirm create status %d loc=%q", code, hdr.Get("Location"))
	}
	agentID := strings.TrimPrefix(hdr.Get("Location"), "/agents/")
	agent, err := h.st.GetAgent(context.Background(), user.ID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	if agent.HostKind != store.HostKindDocker || agent.Size != "2:3072" {
		t.Fatalf("created agent = %+v", agent)
	}
	waitMachine(t, h, agent, ip, "Pause")
	if len(microFake.Creates) != 0 || len(dockerFake.Creates) != 1 {
		t.Fatalf("expected create only on dockerFake: micro=%d docker=%d", len(microFake.Creates), len(dockerFake.Creates))
	}
}

func TestAdvancedFormRejectsUnconfiguredHostKind(t *testing.T) {
	ip := "203.0.113.183:9"
	h := newHarness(t)
	h.srv.SetDevEcho(false)
	microFake := host.NewFake()
	h.srv.SetHost(microFake, "example.invalid/castbot-runtime:v1", "https://castbot.example")

	user, sess := h.account("single@example.com", "Alex", "correct-horse-1")
	addModelKey(t, h, user.ID)
	h.login("single@example.com", "correct-horse-1", sess, ip, false)
	sec, err := h.st.SystemSection(context.Background(), user.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}

	code, body, _ := h.do(http.MethodPost, "/new-agent", h.form(url.Values{
		"form":         {"agent"},
		"confirm":      {"advanced"},
		"name":         {"RejectedDocker"},
		"section":      {sec.ID},
		"model":        {defaultModelID()},
		"instructions": {"Try docker on microvm-only server."},
		"host_kind":    {"docker"},
		"cpu":          {""},
		"memory_gib":   {""},
	}), ip, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unconfigured docker host, got %d", code)
	}
	if !strings.Contains(body, "That machine host is not configured on this server.") {
		t.Fatalf("missing inline host error:\n%s", body)
	}
	if len(microFake.Creates) != 0 {
		t.Fatalf("unexpected create on microFake")
	}
}
