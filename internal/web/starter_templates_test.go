package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/scott/castbot/internal/agentskill"
	"github.com/scott/castbot/internal/run"
	"github.com/scott/castbot/internal/starter"
)

func TestStarterTemplatesGalleryAndDraftFlow(t *testing.T) {
	clearServerProviderKeys(t)
	h, fake, _ := createLab(t)
	user, secret := h.account("tpl-owner@example.com", "Ada", "correct-horse-1")
	other, otherSecret := h.account("tpl-other@example.com", "Bea", "correct-horse-1")
	ip := "203.0.113.210:1"
	h.login("tpl-owner@example.com", "correct-horse-1", secret, ip, false)

	code, heroBody, _ := h.do(http.MethodGet, "/new-agent", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(heroBody, "/new-agent?tab=templates") {
		t.Fatalf("GET /new-agent = %d missing templates link", code)
	}
	code, body, _ := h.do(http.MethodGet, "/new-agent?tab=templates", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /new-agent?tab=templates = %d", code)
	}
	for _, tmpl := range starter.All() {
		if !strings.Contains(body, tmpl.Name) || !strings.Contains(body, `value="`+tmpl.Slug+`"`) {
			t.Fatalf("missing starter template %s on /new-agent?tab=templates", tmpl.Slug)
		}
	}
	if strings.ContainsRune(body, '\u2014') {
		t.Fatal("/new-agent?tab=templates contains em dash")
	}

	// Category filtering shows matching category templates.
	code, filtered, _ := h.do(http.MethodGet, "/new-agent?tab=templates&category=Engineering", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(filtered, "PR Reviewer") || !strings.Contains(filtered, "Issue Triager") {
		t.Fatalf("category filter Engineering failed: %d", code)
	}
	if strings.Contains(filtered, "Content Editor") {
		t.Fatal("category filter Engineering included non-Engineering template")
	}

	// CSRF is required for template selection.
	code, _, _ = h.do(http.MethodPost, "/new-agent/template", url.Values{"slug": {"pr-reviewer"}}.Encode(), ip, nil)
	if code != http.StatusForbidden {
		t.Fatalf("template post without csrf = %d, want 403", code)
	}

	// Unknown template slug returns 400.
	code, _, _ = h.do(http.MethodPost, "/new-agent/template", url.Values{
		"csrf": {h.csrf},
		"slug": {"does-not-exist"},
	}.Encode(), ip, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("unknown template = %d, want 400", code)
	}

	// Selecting a template pre-populates createDraft and keeps model key gate intact.
	code, _, hdr := h.do(http.MethodPost, "/new-agent/template", url.Values{
		"csrf": {h.csrf},
		"slug": {"research-analyst"},
	}.Encode(), ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/new-agent" {
		t.Fatalf("apply template = %d loc=%q", code, hdr.Get("Location"))
	}
	_, cardBody, _ := h.do(http.MethodGet, "/new-agent", "", ip, nil)
	if !strings.Contains(cardBody, "Research Analyst") || !strings.Contains(cardBody, "Medium, 2 vCPU / 4 GiB") {
		t.Fatalf("setup card missing template data:\n%s", cardBody)
	}
	if !strings.Contains(cardBody, "Add a model key first.") {
		t.Fatal("missing model key gate was bypassed")
	}
	if !strings.Contains(cardBody, "Weekly landscape brief") {
		t.Fatal("setup card missing starter routine hint")
	}

	// Cross-user isolation: another user cannot read or confirm this draft.
	draftRow, err := h.st.LoadCreateDraft(context.Background(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	savedJar, savedCSRF := h.jar, h.csrf
	h.switchUser("tpl-other@example.com", "correct-horse-1", otherSecret, "203.0.113.211:1")
	code, _, _ = h.do(http.MethodGet, "/new-agent/drafts/"+draftRow.ID, "", "203.0.113.211:1", nil)
	if code != http.StatusNotFound {
		t.Fatalf("other user draft read = %d, want 404", code)
	}
	code, _, _ = h.do(http.MethodPost, "/new-agent/create", url.Values{
		"csrf":    {h.csrf},
		"confirm": {"card"},
		"draft":   {draftRow.ID},
	}.Encode(), "203.0.113.211:1", nil)
	if code != http.StatusNotFound {
		t.Fatalf("other user draft confirm = %d, want 404", code)
	}
	if len(agentRows(t, h, other.ID)) != 0 {
		t.Fatal("other user created agent from foreign draft")
	}

	// Restore owner session, add model key, and confirm Create.
	h.jar, h.csrf = savedJar, savedCSRF
	addModelKey(t, h, user.ID)
	code, _, hdr = h.do(http.MethodPost, "/new-agent/create", url.Values{
		"csrf":    {h.csrf},
		"confirm": {"card"},
		"draft":   {draftRow.ID},
	}.Encode(), ip, nil)
	if code != http.StatusSeeOther || !strings.HasPrefix(hdr.Get("Location"), "/agents/") {
		t.Fatalf("confirm template agent = %d loc=%q", code, hdr.Get("Location"))
	}
	made := agentNamed(t, h, user.ID, "Research Analyst")
	if made.Size != "2:4096" {
		t.Fatalf("expected Medium tier 2:4096, got %q", made.Size)
	}
	waitBoot(t, h, user.ID, made.ID)
	vms, err := fake.List(context.Background())
	if err != nil || len(vms) == 0 {
		t.Fatalf("expected machine creation after template confirm: vms=%d err=%v", len(vms), err)
	}

	// Machine quota is still enforced when creating from a template.
	if err := h.st.SetQuota(context.Background(), user.ID, 1); err != nil {
		t.Fatal(err)
	}
	code, _, _ = h.do(http.MethodPost, "/new-agent/template", url.Values{
		"csrf": {h.csrf},
		"slug": {"ops-watchdog"},
	}.Encode(), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("apply second template = %d", code)
	}
	draft2, err := h.st.LoadCreateDraft(context.Background(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	code, quotaBody, _ := h.do(http.MethodPost, "/new-agent/create", url.Values{
		"csrf":    {h.csrf},
		"confirm": {"card"},
		"draft":   {draft2.ID},
	}.Encode(), ip, nil)
	if code != http.StatusConflict || !strings.Contains(quotaBody, "machine limit") {
		t.Fatalf("expected 409 machine limit, got %d", code)
	}
}

func TestRoutinesPanelStarterSuggestions(t *testing.T) {
	h := newHarness(t)
	user, secret := h.account("rtpl-owner@example.com", "Ada", "correct-horse-1")
	ip := "203.0.113.212:1"
	h.login("rtpl-owner@example.com", "correct-horse-1", secret, ip, false)
	agent := seedCaller(t, h, user, "Scout")

	// Empty state shows starter routine templates.
	code, emptyBody, _ := h.do(http.MethodGet, "/agents/"+agent.ID+"?panel=routines", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("GET routines empty = %d", code)
	}
	if !strings.Contains(emptyBody, "Starter routine templates") || !strings.Contains(emptyBody, "Alert webhook triage") || !strings.Contains(emptyBody, "Weekday morning digest") {
		t.Fatalf("routines empty state missing starter templates")
	}

	// New routine editor shows starter routine templates and pre-fills webhook template.
	code, editBody, _ := h.do(http.MethodGet, "/agents/"+agent.ID+"?panel=routines&routine=new&idea=ops-alert-webhook", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("GET routines new with template = %d", code)
	}
	if !strings.Contains(editBody, "Start from a template") || !strings.Contains(editBody, "Alert webhook triage") {
		t.Fatalf("routine editor missing template strip or pre-filled name")
	}
	if !strings.Contains(editBody, `value="webhook" checked`) {
		t.Fatalf("webhook starter routine did not pre-select webhook trigger")
	}
	if !strings.Contains(editBody, `value="deny" checked`) {
		t.Fatalf("starter routine approval policy was not applied")
	}
}

func TestMachineCreateAgentFromTemplateAndFence(t *testing.T) {
	clearServerProviderKeys(t)
	h := newHarness(t)
	user, _ := h.account("tpl-mcp@example.com", "Ada", "correct-horse-1")
	addModelKey(t, h, user.ID)
	caller := seedCaller(t, h, user, "Ada")
	token := guestToken(t, h, caller)
	ip := "203.0.113.213:1"

	// list_agent_templates returns curated slugs.
	code, listed := machinePost(t, h, ip, token, caller.ID, "/agents", `{"name":"list_agent_templates","arguments":{}}`)
	if code != http.StatusOK || !strings.Contains(listed, "pr-reviewer") || !strings.Contains(listed, "ops-watchdog") {
		t.Fatalf("list_agent_templates = %d %s", code, listed)
	}

	// Unknown template fails cleanly.
	rawBad, _ := json.Marshal(map[string]any{
		"name":      agentskill.ToolCreate,
		"arguments": map[string]string{"template": "nope"},
	})
	code, badResp := machinePost(t, h, ip, token, caller.ID, "/agents", string(rawBad))
	if code != http.StatusOK || !strings.Contains(badResp, `"error":true`) {
		t.Fatalf("unknown template mcp = %d %s", code, badResp)
	}

	// Valid template creates agent with template instructions.
	rawGood, _ := json.Marshal(map[string]any{
		"name":      agentskill.ToolCreate,
		"arguments": map[string]string{"template": "pr-reviewer", "name": "CodeCheck"},
	})
	code, goodResp := machinePost(t, h, ip, token, caller.ID, "/agents", string(rawGood))
	if code != http.StatusOK || !strings.Contains(goodResp, "Created CodeCheck") || strings.Contains(goodResp, `"error":true`) {
		t.Fatalf("template create mcp = %d %s", code, goodResp)
	}
	made := agentNamed(t, h, user.ID, "CodeCheck")
	b, err := h.st.LatestBundle(context.Background(), user.ID, made.ID)
	if err != nil || !strings.Contains(b.Instructions, "Blocker, Suggestion, Nit") {
		t.Fatalf("created agent missing template instructions: err=%v", err)
	}

	// Fallback castbot-create fence with template slug also works.
	th, err := h.st.DMThread(context.Background(), user.ID, caller.ID)
	if err != nil {
		t.Fatal(err)
	}
	runRow, err := h.st.CreateRun(context.Background(), user.ID, th.ID, caller.ID)
	if err != nil {
		t.Fatal(err)
	}
	userMsg, err := h.st.CreateMessage(context.Background(), user.ID, th.ID, "user", user.ID, "Make an ops watchdog")
	if err != nil {
		t.Fatal(err)
	}
	_ = h.st.SetMessageRun(context.Background(), user.ID, userMsg.ID, runRow.ID)
	replyMsg, err := h.st.CreateMessage(context.Background(), user.ID, th.ID, "agent", caller.ID, "Creating it.\n\n```castbot-create\n{\"template\":\"ops-watchdog\",\"name\":\"Watchdog\"}\n```")
	if err != nil {
		t.Fatal(err)
	}
	_ = h.st.SetMessageRun(context.Background(), user.ID, replyMsg.ID, runRow.ID)
	h.srv.maybeCreate(run.Job{UserID: user.ID, AgentID: caller.ID, RunID: runRow.ID, MessageID: userMsg.ID})
	wd := agentNamed(t, h, user.ID, "Watchdog")
	if wd.UserID != user.ID {
		t.Fatalf("fence template agent not created")
	}
}
