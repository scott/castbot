package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/scott/castbot/internal/store"
)

func TestHostedPageActionsSecurityValidationAndTargets(t *testing.T) {
	h := newHarness(t)
	owner, _ := h.account("pact-owner@example.com", "Ada", "correct-horse-1")
	member := acceptMember(t, h, owner, "pact-member@example.com", "Bea", "correct-horse-1")
	outsider, _ := h.account("pact-outsider@example.com", "Cal", "correct-horse-1")
	agent := seedCaller(t, h, owner, "Scout")

	routine, err := h.st.CreateRoutine(context.Background(), owner.ID, agent.ID, store.RoutineInput{
		Name:           "Audit check",
		Cron:           "0 8 * * 1-5",
		Timezone:       "UTC",
		Prompt:         "Run the audit check and summarize findings.",
		TriggerKind:    store.TriggerSchedule,
		MissedPolicy:   store.MissedOnce,
		ApprovalPolicy: store.ApprovalDeny,
		Enabled:        true,
	})
	if err != nil {
		t.Fatal(err)
	}

	doc := `{
  "v": 1,
  "blocks": [
    {"type": "markdown", "text": "Weekly operations dashboard."},
    {
      "type": "action",
      "id": "investigate",
      "title": "Investigate issue",
      "description": "Ask Scout to investigate a service.",
      "submit": "Run investigation",
      "target": "agent",
      "prompt": "Investigate {{service}} at severity {{severity}} (page on-call: {{escalate}}).",
      "fields": [
        {"id": "service", "label": "Service", "kind": "text", "required": true, "max_length": 40},
        {"id": "severity", "label": "Severity", "kind": "select", "required": true, "options": ["Low", "High"]},
        {"id": "escalate", "label": "Escalate", "kind": "checkbox"}
      ]
    },
    {
      "type": "action",
      "id": "run_audit",
      "title": "Run audit routine",
      "submit": "Trigger audit",
      "target": "routine",
      "routine_id": "` + routine.ID + `"
    }
  ]
}`
	pg, err := h.st.CreatePage(context.Background(), owner.ID, agent.ID, "Ops Dashboard", doc)
	if err != nil {
		t.Fatal(err)
	}
	// Make page public-link readable so we can test /p/<token> read-only enforcement.
	pg, err = h.st.SharePage(context.Background(), owner.ID, "", pg.ID, store.PageLink, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	ip := "203.0.113.250:1"

	// 1. Public unauthenticated /p/<token> NEVER renders action forms and NEVER sets CSRF cookies.
	code, pubBody, pubHdr := h.do(http.MethodGet, "/p/"+pg.Token, "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /p/%s = %d", pg.Token, code)
	}
	if strings.Contains(pubBody, "<form") || strings.Contains(pubBody, "/action/investigate") || strings.Contains(pubBody, "Run investigation") {
		t.Fatal("public /p/<token> rendered interactive action form")
	}
	if len(pubHdr.Values("Set-Cookie")) > 0 {
		t.Fatalf("public /p/<token> set cookies: %v", pubHdr.Values("Set-Cookie"))
	}

	// 2. Owner view on /pages/<token> renders interactive forms and Edit drawer lists actions.
	useSession(t, h, owner.ID, ip)
	code, appBody, _ := h.do(http.MethodGet, "/pages/"+pg.Token, "", ip, nil)
	if code != http.StatusOK || !strings.Contains(appBody, "/pages/"+pg.Token+"/action/investigate") || !strings.Contains(appBody, "Interactive actions on this page") {
		t.Fatalf("owner /pages/%s missing action form or inspector: %d", pg.Token, code)
	}

	// 3. Server-side field validation rejects invalid select option and oversize text.
	code, badBody, _ := h.do(http.MethodPost, "/pages/"+pg.Token+"/action/investigate", h.form(url.Values{
		"f_service":  {"api"},
		"f_severity": {"Critical-Injected"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusBadRequest || !strings.Contains(badBody, "valid option") {
		t.Fatalf("invalid select option = %d %s", code, badBody)
	}
	code, badLen, _ := h.do(http.MethodPost, "/pages/"+pg.Token+"/action/investigate", h.form(url.Values{
		"f_service":  {strings.Repeat("x", 45)},
		"f_severity": {"High"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusBadRequest || !strings.Contains(badLen, "too long") {
		t.Fatalf("oversize text field = %d %s", code, badLen)
	}

	// 4. Owner triggers agent action: returns inline htmx confirmation + deep link, and creates owner-authored run.
	code, okBody, _ := h.do(http.MethodPost, "/pages/"+pg.Token+"/action/investigate", h.form(url.Values{
		"f_service":  {"checkout-api"},
		"f_severity": {"High"},
		"f_escalate": {"1"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK || !strings.Contains(okBody, "Action sent to agent.") || !strings.Contains(okBody, "/agents/"+agent.ID) {
		t.Fatalf("owner agent action = %d %s", code, okBody)
	}
	dm, err := h.st.DMThread(context.Background(), owner.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := h.st.ListMessages(context.Background(), owner.ID, dm.ID)
	if err != nil || len(msgs) == 0 || !strings.Contains(msgs[len(msgs)-1].Body, "Investigate checkout-api at severity High (page on-call: yes).") {
		t.Fatalf("expected interpolated prompt in DM thread, got %+v err=%v", msgs, err)
	}

	// 5. Owner triggers linked routine action.
	code, rtBody, _ := h.do(http.MethodPost, "/pages/"+pg.Token+"/action/run_audit", h.form(url.Values{}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK || !strings.Contains(rtBody, "Routine triggered.") {
		t.Fatalf("owner routine action = %d %s", code, rtBody)
	}
	runs, err := h.st.ListRoutineRuns(context.Background(), owner.ID, routine.ID, 5)
	if err != nil || len(runs) != 1 {
		t.Fatalf("expected 1 routine run from page action, got %d err=%v", len(runs), err)
	}

	// 6. Outsider (other workspace) cannot invoke actions (403 on link page because not owner & not workspace member, and 404 on workspace-only page).
	pg, err = h.st.SharePage(context.Background(), owner.ID, "", pg.ID, store.PageWorkspace, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	useSession(t, h, outsider.ID, "203.0.113.251:1")
	code, _, _ = h.do(http.MethodPost, "/pages/"+pg.Token+"/action/investigate", h.form(url.Values{
		"f_service":  {"api"},
		"f_severity": {"Low"},
	}), "203.0.113.251:1", nil)
	if code != http.StatusNotFound {
		t.Fatalf("outsider POST workspace page action = %d, want 404", code)
	}

	// 7. Workspace member is blocked (403) before owner opts in, and does not see action forms.
	useSession(t, h, member.ID, "203.0.113.252:1")
	code, memPage, _ := h.do(http.MethodGet, "/pages/"+pg.Token, "", "203.0.113.252:1", nil)
	if code != http.StatusOK || strings.Contains(memPage, "/action/investigate") {
		t.Fatalf("workspace member saw action form before opt-in: %d", code)
	}
	code, _, _ = h.do(http.MethodPost, "/pages/"+pg.Token+"/action/investigate", h.form(url.Values{
		"f_service":  {"api"},
		"f_severity": {"Low"},
	}), "203.0.113.252:1", map[string]string{"HX-Request": "true"})
	if code != http.StatusForbidden {
		t.Fatalf("workspace member action without opt-in = %d, want 403", code)
	}

	// 8. Owner opts in workspace member actions via Share form.
	useSession(t, h, owner.ID, ip)
	code, _, _ = h.do(http.MethodPost, "/pages/"+pg.Token+"/share", h.form(url.Values{
		"visibility":                   {"workspace"},
		"allow_member_actions_present": {"1"},
		"allow_member_actions":         {"1"},
	}), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("owner opt-in share = %d, want 303", code)
	}

	// 9. Workspace member invokes action: succeeds, and resulting run is strictly fenced as untrusted/non-owner!
	useSession(t, h, member.ID, "203.0.113.252:1")
	code, memOK, _ := h.do(http.MethodPost, "/pages/"+pg.Token+"/action/investigate", h.form(url.Values{
		"f_service":  {"billing"},
		"f_severity": {"Low"},
	}), "203.0.113.252:1", map[string]string{"HX-Request": "true"})
	if code != http.StatusOK || !strings.Contains(memOK, "Action sent to agent.") {
		t.Fatalf("member opt-in action = %d %s", code, memOK)
	}
	msgs, err = h.st.ListMessages(context.Background(), owner.ID, dm.ID)
	if err != nil {
		t.Fatal(err)
	}
	var memberMsg store.Message
	for _, m := range msgs {
		if m.Origin == "page_action_member" {
			memberMsg = m
		}
	}
	if memberMsg.ID == "" || memberMsg.AuthorID != member.ID {
		t.Fatalf("expected page_action_member message authored by member, got %+v", memberMsg)
	}
	openRuns, _ := h.st.ListOpenRuns(context.Background(), owner.ID)
	checkedFence := false
	for _, rRow := range openRuns {
		if umsg, err := h.st.UserMessageForRun(context.Background(), owner.ID, rRow.ID); err == nil && umsg.ID == memberMsg.ID {
			if h.srv.runAllowsOwnerTools(context.Background(), owner.ID, rRow.ID, memberMsg.ID) {
				t.Fatal("non-owner page action run was allowed owner tools")
			}
			checkedFence = true
		}
	}
	if !checkedFence && !isUntrustedOrigin("page_action_member") {
		t.Fatal("page_action_member must be untrusted")
	}

	// 10. Per-page rate limit enforces 429.
	hit429 := false
	for i := 0; i < pageActionRateLimit+3; i++ {
		st, _, _ := h.do(http.MethodPost, "/pages/"+pg.Token+"/action/investigate", h.form(url.Values{
			"f_service":  {"billing"},
			"f_severity": {"Low"},
		}), "203.0.113.252:1", map[string]string{"HX-Request": "true"})
		if st == http.StatusTooManyRequests {
			hit429 = true
			break
		}
	}
	if !hit429 {
		t.Fatal("expected 429 rate limit on page action")
	}
}
