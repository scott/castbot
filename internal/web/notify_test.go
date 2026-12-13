package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/notify"
	"github.com/scott/castbot/internal/run"
	"github.com/scott/castbot/internal/runtime"
	"github.com/scott/castbot/internal/store"
)

type captureSender struct {
	mu      sync.Mutex
	events  []notify.Payload
	targets []string
}

func (c *captureSender) Send(_ context.Context, _, targetID string, p notify.Payload) error {
	c.mu.Lock()
	c.events = append(c.events, p)
	c.targets = append(c.targets, targetID)
	c.mu.Unlock()
	return nil
}

func (c *captureSender) snapshot() []notify.Payload {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]notify.Payload, len(c.events))
	copy(out, c.events)
	return out
}

func attachNotifyChannel(t *testing.T, h *harness, userID string) *captureSender {
	t.Helper()
	_, err := h.st.CreateNotificationChannel(context.Background(), userID, store.NotificationChannelInput{
		Kind:       store.NotifyKindSlack,
		Enabled:    true,
		ConfigJSON: `{"channel":"#alerts"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	cap := &captureSender{}
	h.srv.SetNotifySender(notify.ChannelSlack, cap)
	return cap
}

func waitNotifyCount(t *testing.T, cap *captureSender, want int) []notify.Payload {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		got := cap.snapshot()
		if len(got) >= want {
			return got
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d notifications, got %d: %+v", want, len(cap.snapshot()), cap.snapshot())
	return nil
}

func TestNotifyRuntimeApprovalPendingEmitsAndScrubs(t *testing.T) {
	sample := "demo-fixture-" + "1234567890"
	h, _, user, agent, ip := newAsk(t, map[string]any{
		"command": "run-check --header 'Bearer " + sample + "' https://example.invalid",
	}, nil)
	h.srv.SetPublicURL("https://castbot.example")
	cap := attachNotifyChannel(t, h, user.ID)

	sendPrompt(t, h, agent, ip, "Fetch the status")
	ap := waitPending(t, h, user.ID)

	events := waitNotifyCount(t, cap, 1)
	if events[0].Kind != notify.KindApproval || events[0].EventID != ap.ID {
		t.Fatalf("unexpected notification: %+v", events[0])
	}
	wantURL := "https://castbot.example/approvals/" + ap.ID
	if events[0].URL != wantURL {
		t.Fatalf("url = %q, want %q", events[0].URL, wantURL)
	}
	if strings.Contains(events[0].Body, sample) {
		t.Fatalf("secret leaked into notification body: %q", events[0].Body)
	}
}

func TestNotifyRuntimeApprovalSkipsAutoAlwaysAndRoutineDeny(t *testing.T) {
	t.Run("auto", func(t *testing.T) {
		h, _, user, agent, ip := newAsk(t, map[string]any{"command": "ls workspace-marker"}, nil)
		cap := attachNotifyChannel(t, h, user.ID)
		if err := h.st.SaveConnectionLevels(context.Background(), user.ID, connect.Shell, map[string]string{"bash": "auto"}); err != nil {
			t.Fatal(err)
		}
		sendPrompt(t, h, agent, ip, "List the workspace")
		_ = waitAutoDecision(t, h, user.ID, agent.ID)
		time.Sleep(100 * time.Millisecond)
		if got := cap.snapshot(); len(got) != 0 {
			t.Fatalf("auto-approved card emitted notifications: %+v", got)
		}
		rows, err := h.st.ListNotificationDeliveries(context.Background(), user.ID, 10)
		if err != nil || len(rows) != 0 {
			t.Fatalf("auto-approved card enqueued deliveries: %+v (%v)", rows, err)
		}
	})

	t.Run("always_prompt_grant", func(t *testing.T) {
		ask := newSeqAsk("SECRETTKN-96")
		up := httptest.NewServer(ask)
		t.Cleanup(up.Close)
		h := newHarnessWith(t, runtime.NewHTTP(up.URL))
		h.srv.pauseSweeps()
		ip := "203.0.113.196:9"
		user, pass := h.account("always-notify@example.com", "Demo User", "correct-horse-1")
		h.login("always-notify@example.com", "correct-horse-1", pass, ip, false)
		cap := attachNotifyChannel(t, h, user.ID)
		agent := h.newAgent(ip, "Atlas")

		sendPrompt(t, h, agent, ip, "Draft the notes")
		first := waitPending(t, h, user.ID)
		// First pending approval notifies once.
		waitNotifyCount(t, cap, 1)

		// Click "Always approve" so the second permission on the same prompt is auto-granted.
		code, _ := postAlways(h, first, ip)
		if code != http.StatusOK {
			t.Fatalf("postAlways %d", code)
		}
		h.waitRuns(user.ID, agentThread(t, h, user.ID, agent.ID))
		time.Sleep(100 * time.Millisecond)

		rows, err := h.st.ListNotificationDeliveries(context.Background(), user.ID, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].EventID != first.ID {
			t.Fatalf("expected only first approval to notify, got %+v", rows)
		}
	})

	t.Run("routine_deny", func(t *testing.T) {
		h, user, agent, ip := routineFixture(t, "deny-notify@example.com")
		cap := attachNotifyChannel(t, h, user.ID)
		routine := makeRoutine(t, h, user.ID, agent.ID, store.ApprovalDeny, store.MissedOnce)
		block := make(chan struct{})
		client := &scriptClient{block: block, frames: []runtime.Frame{{
			Data:      `{"jsonrpc":"2.0","result":{"metadata":{"permissionRequest":{"id":"req-deny-1","tool":"git_push","arguments":{"remote":"origin"}}}}}`,
			DataEvent: true,
		}}}
		h.srv.SetClient(client)
		t.Cleanup(func() { close(block) })

		code, _, _ := h.do(http.MethodPost, "/agents/"+agent.ID+"/routines/"+routine.ID+"/run", h.form(nil), ip, nil)
		if code != http.StatusSeeOther {
			t.Fatalf("run %d", code)
		}
		rr := waitRoutine(t, h, user.ID, routine.ID, func(row store.RoutineRun) bool { return row.RunID != "" })
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			rows, err := h.st.ListRunApprovals(context.Background(), user.ID, rr.RunID)
			if err == nil && len(rows) == 1 && rows[0].Status == "denied" {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)
		for _, ev := range cap.snapshot() {
			if ev.Kind == notify.KindApproval {
				t.Fatalf("routine-denied approval emitted notification: %+v", ev)
			}
		}
	})
}

func TestNotifyConnectSecretAndDeleteHooks(t *testing.T) {
	ip := "203.0.113.197:9"
	h := newHarness(t)
	h.srv.SetPublicURL("https://castbot.example")
	user, pass := h.account("hooks@example.com", "Ada", "correct-horse-1")
	h.login("hooks@example.com", "correct-horse-1", pass, ip, false)
	cap := attachNotifyChannel(t, h, user.ID)
	agent := vaultAgent(t, h.st, user.ID, "Atlas")
	ctx := context.Background()

	// 1. Connect approval via gateApproval emits connect_approval.
	call := connect.Call{
		Connection: "github",
		Method:     "POST",
		URL:        "https://api.github.com/repos/demo/app/issues",
		Hash:       connect.RequestHash("POST", "https://api.github.com/repos/demo/app/issues", []byte(`{"title":"hi"}`)),
		Summary:    "Create issue in demo/app",
	}
	if err := h.srv.gateApproval(ctx, user.ID, agent.ID, call); err != connect.ErrApproval {
		t.Fatalf("gateApproval err = %v", err)
	}
	events := waitNotifyCount(t, cap, 1)
	if events[0].Kind != notify.KindConnectApproval || !strings.HasPrefix(events[0].URL, "https://castbot.example/connect-approvals/") {
		t.Fatalf("unexpected connect notification: %+v", events[0])
	}

	// 2. Named env secret request via beginEnvSecret emits secret_request.
	reqRow, res := h.srv.beginEnvSecret(ctx, user.ID, agent.ID, "", "", "DEMO_API_KEY", "Demo API", "Needed to fetch metrics")
	if res != "card" {
		t.Fatalf("beginEnvSecret = %q", res)
	}
	events = waitNotifyCount(t, cap, 2)
	if events[1].Kind != notify.KindSecretRequest || events[1].EventID != reqRow.ID || events[1].URL != "https://castbot.example/secret-requests/"+reqRow.ID {
		t.Fatalf("unexpected secret_request notification: %+v", events[1])
	}

	// 3. Secret delete via beginSecretDelete emits secret_delete.
	if _, err := h.st.CreateSecret(ctx, user.ID, store.SecretInput{Name: "OLD_API_KEY", Label: "Old API", Value: "demo-old-val"}); err != nil {
		t.Fatal(err)
	}
	delRow, res := h.srv.beginSecretDelete(ctx, user.ID, agent.ID, "", "", "OLD_API_KEY", "No longer used")
	if res != "card" {
		t.Fatalf("beginSecretDelete = %q", res)
	}
	events = waitNotifyCount(t, cap, 3)
	wantDelURL := "https://castbot.example/agents/" + agent.ID + "?panel=approvals#appr-" + delRow.ID
	if events[2].Kind != notify.KindSecretDelete || events[2].EventID != delRow.ID || events[2].URL != wantDelURL {
		t.Fatalf("unexpected secret_delete notification: %+v", events[2])
	}
}

func TestNotifyRoutineOutcomes(t *testing.T) {
	h, user, agent, _ := routineFixture(t, "routine-notify@example.com")
	h.srv.SetPublicURL("https://castbot.example")
	cap := attachNotifyChannel(t, h, user.ID)
	ctx := context.Background()

	newRoutineRun := func(name string) (store.RoutineRun, store.Run) {
		r, err := h.st.CreateRoutine(ctx, user.ID, agent.ID, store.RoutineInput{
			Name: name, Cron: "0 8 * * *", Timezone: "UTC", Prompt: "Check status",
			MissedPolicy: store.MissedOnce, ApprovalPolicy: store.ApprovalWait, Enabled: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		claimed, err := h.st.ClaimManual(ctx, user.ID, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		rr, _, runRow, err := h.st.BeginRoutineExecution(ctx, user.ID, claimed.ID)
		if err != nil {
			t.Fatal(err)
		}
		return rr, runRow
	}

	// 1. Failed routine emits routine_failed with thread deep link.
	rrFail, runFail := newRoutineRun("Morning digest")
	_, _ = h.st.FailRun(ctx, user.ID, runFail.ID, "The machine did not wake", 0)
	h.srv.settleRoutine(run.Job{UserID: user.ID, AgentID: agent.ID, ThreadID: rrFail.ThreadID, RunID: runFail.ID}, "failed")
	events := waitNotifyCount(t, cap, 1)
	if events[0].Kind != notify.KindRoutineFailed || events[0].EventID != rrFail.ID {
		t.Fatalf("unexpected failed event: %+v", events[0])
	}
	wantURL := "https://castbot.example/agents/" + agent.ID + "?thread=" + rrFail.ThreadID
	if events[0].URL != wantURL {
		t.Fatalf("url = %q, want %q", events[0].URL, wantURL)
	}

	// 2. Expired approval routine emits routine_expired.
	rrExp, runExp := newRoutineRun("Nightly sync")
	ap, err := h.st.RecordPermission(ctx, user.ID, runExp.ID, []byte(`{"id":"req-exp","tool":"bash","arguments":{"command":"ls"}}`), h.st.Now().Add(-time.Minute), 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.ExpireDue(ctx); err != nil {
		t.Fatal(err)
	}
	_ = ap
	_, _, _ = h.st.FinishRun(ctx, user.ID, runExp.ID, "done", 1)
	h.srv.settleRoutine(run.Job{UserID: user.ID, AgentID: agent.ID, ThreadID: rrExp.ThreadID, RunID: runExp.ID}, "done")
	events = waitNotifyCount(t, cap, 2)
	if events[1].Kind != notify.KindRoutineExpired || events[1].EventID != rrExp.ID {
		t.Fatalf("unexpected expired event: %+v", events[1])
	}

	// 3. Done routine suppressed by default (on_routine_success=false).
	rrDone1, runDone1 := newRoutineRun("Quiet check")
	_, _, _ = h.st.FinishRun(ctx, user.ID, runDone1.ID, "done", 1)
	h.srv.settleRoutine(run.Job{UserID: user.ID, AgentID: agent.ID, ThreadID: rrDone1.ThreadID, RunID: runDone1.ID}, "done")
	time.Sleep(100 * time.Millisecond)
	if got := cap.snapshot(); len(got) != 2 {
		t.Fatalf("routine_done should be suppressed by default, got %+v", got)
	}

	// 4. Enable on_routine_success=true -> done routine emits routine_done.
	if _, err := h.st.UpsertNotificationPrefs(ctx, user.ID, store.NotificationPrefs{
		OnApproval:       true,
		OnSecretRequest:  true,
		OnRoutineFailure: true,
		OnRoutineSuccess: true,
	}); err != nil {
		t.Fatal(err)
	}
	rrDone2, runDone2 := newRoutineRun("Verbose check")
	_, _, _ = h.st.FinishRun(ctx, user.ID, runDone2.ID, "done", 1)
	h.srv.settleRoutine(run.Job{UserID: user.ID, AgentID: agent.ID, ThreadID: rrDone2.ThreadID, RunID: runDone2.ID}, "done")
	events = waitNotifyCount(t, cap, 3)
	if events[2].Kind != notify.KindRoutineDone || events[2].EventID != rrDone2.ID {
		t.Fatalf("unexpected routine_done event: %+v", events[2])
	}
}

func TestDeepLinkRedirectsAuthorization(t *testing.T) {
	ipA := "203.0.113.201:9"
	ipB := "203.0.113.202:9"
	h := newHarness(t)
	ctx := context.Background()

	userA, passA := h.account("deeplink-a@example.com", "User A", "correct-horse-1")
	userB, passB := h.account("deeplink-b@example.com", "User B", "correct-horse-2")
	h.login("deeplink-a@example.com", "correct-horse-1", passA, ipA, false)
	agentA := h.newAgent(ipA, "Atlas")

	connRow, err := h.st.CreateConnectApproval(ctx, userA.ID, agentA.ID, "", "", "github", "Create issue", "POST", "/repos/a/b/issues", strings.Repeat("a", 64), h.st.Now().Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	secRow, _, err := h.st.CreateSecretRequest(ctx, userA.ID, agentA.ID, "", "", "github", "Need token", h.st.Now().Add(60*time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	// Owner A gets 302 redirects to exact agent panel anchors.
	code, _, hdr := h.do(http.MethodGet, "/connect-approvals/"+connRow.ID, "", ipA, nil)
	wantConnLoc := "/agents/" + agentA.ID + "?panel=approvals#appr-" + connRow.ID
	if code != http.StatusFound || hdr.Get("Location") != wantConnLoc {
		t.Fatalf("owner connect redirect: code=%d loc=%q want=%q", code, hdr.Get("Location"), wantConnLoc)
	}

	code, _, hdr = h.do(http.MethodGet, "/secret-requests/"+secRow.ID, "", ipA, nil)
	wantSecLoc := "/agents/" + agentA.ID + "?panel=approvals#secret-" + secRow.ID
	if code != http.StatusFound || hdr.Get("Location") != wantSecLoc {
		t.Fatalf("owner secret redirect: code=%d loc=%q want=%q", code, hdr.Get("Location"), wantSecLoc)
	}

	// Unauthenticated caller gets redirected to /login.
	anon := newHarness(t)
	_ = anon
	useSession(t, h, userB.ID, ipB)
	_ = passB

	// User B cannot read User A's connect approval or secret request (404).
	code, _, _ = h.do(http.MethodGet, "/connect-approvals/"+connRow.ID, "", ipB, nil)
	if code != http.StatusNotFound {
		t.Fatalf("user B connect-approval status = %d, want 404", code)
	}
	code, _, _ = h.do(http.MethodGet, "/secret-requests/"+secRow.ID, "", ipB, nil)
	if code != http.StatusNotFound {
		t.Fatalf("user B secret-request status = %d, want 404", code)
	}

	// Signed-out request redirects to /login.
	h.mu.Lock()
	h.jar = map[string]*http.Cookie{}
	h.mu.Unlock()
	code, _, hdr = h.do(http.MethodGet, "/connect-approvals/"+connRow.ID, "", ipB, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/login" {
		t.Fatalf("anon connect redirect: code=%d loc=%q", code, hdr.Get("Location"))
	}
	code, _, hdr = h.do(http.MethodGet, "/secret-requests/"+secRow.ID, "", ipB, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/login" {
		t.Fatalf("anon secret redirect: code=%d loc=%q", code, hdr.Get("Location"))
	}
}

func TestSetPublicURLIndependentOfSetHost(t *testing.T) {
	h := newHarness(t)
	h.srv.SetPublicURL("https://app.castbot.example/")

	if got := h.srv.publicBase(); got != "https://app.castbot.example" {
		t.Fatalf("publicBase = %q", got)
	}
	m, img, ctrl := h.srv.hostConfig()
	if m != nil || img != "" || ctrl != "" {
		t.Fatalf("hostConfig should stay empty without SetHost: m=%v img=%q ctrl=%q", m, img, ctrl)
	}

	// Attaching a machine host with a distinct controlURL preserves explicit publicURL.
	fake := host.NewFake()
	h.srv.SetHost(fake, "example.invalid/castbot-runtime:test", "https://control.internal/")
	if got := h.srv.publicBase(); got != "https://app.castbot.example" {
		t.Fatalf("publicBase overwritten by SetHost: %q", got)
	}
	m, img, ctrl = h.srv.hostConfig()
	if m != fake || img != "example.invalid/castbot-runtime:test" || ctrl != "https://control.internal" {
		t.Fatalf("unexpected hostConfig: m=%v img=%q ctrl=%q", m, img, ctrl)
	}

	// OAuth ready check works with SetPublicURL alone (no machine host).
	ip := "203.0.113.203:9"
	h2 := newHarness(t)
	_, secret := h2.account("oauth-pub@example.com", "Ada", "correct-horse-1")
	h2.login("oauth-pub@example.com", "correct-horse-1", secret, ip, false)
	registerOAuthTest(t, nil)
	t.Setenv("CASTBOT_OAUTH_OAUTHTEST_CLIENT_ID", "client-test-id")
	t.Setenv("CASTBOT_OAUTH_OAUTHTEST_CLIENT_SECRET", "client-test-secret")
	h2.srv.SetPublicURL("https://public-only.example")
	code, _, hdr := h2.do(http.MethodPost, "/settings/connections/oauthtest/oauth/start", h2.form(nil), ip, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "public-only.example") {
		t.Fatalf("oauth with SetPublicURL only: code=%d loc=%q", code, hdr.Get("Location"))
	}
}
