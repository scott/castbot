package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/scott/castbot/internal/bundle"
	"github.com/scott/castbot/internal/store"
)

type fakeThreadSummarizer struct {
	gotTranscript string
	sum           ThreadSummary
	err           error
}

func (f *fakeThreadSummarizer) SummarizeThread(_ context.Context, _, _, _, transcript string) (ThreadSummary, error) {
	f.gotTranscript = transcript
	return f.sum, f.err
}

func TestSaveThreadActionVisibilityAndAuthz(t *testing.T) {
	h := newHarness(t)
	owner, _ := h.account("st-owner@example.com", "Ada", "correct-horse-1")
	grantee := acceptMember(t, h, owner, "st-grantee@example.com", "Bea", "correct-horse-1")
	outsider, _ := h.account("st-outsider@example.com", "Cal", "correct-horse-1")
	ip := "203.0.113.220:1"

	agent := seedCaller(t, h, owner, "Scout")
	th, err := h.st.DMThread(context.Background(), owner.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Empty thread should not show the save button yet.
	useSession(t, h, owner.ID, ip)
	code, body, _ := h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("GET agent = %d", code)
	}
	if strings.Contains(body, "/save\"") {
		t.Fatal("save button appeared on empty thread")
	}

	// Add owner message and agent reply so the thread is completed.
	if _, err := h.st.CreateMessage(context.Background(), owner.ID, th.ID, "user", owner.ID, "Check docs/ for broken links and summarize findings."); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateMessage(context.Background(), owner.ID, th.ID, "agent", agent.ID, "Checked all 12 docs pages. Found 0 broken links."); err != nil {
		t.Fatal(err)
	}
	code, body, _ = h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, "/agents/"+agent.ID+"/threads/"+th.ID+"/save") {
		t.Fatalf("save button missing on completed owner thread: %d", code)
	}

	// Share agent with grantee (workspace member): grantee must NOT see button and must get 404.
	if err := h.st.ShareAgent(context.Background(), owner.ID, agent.ID, grantee.ID); err != nil {
		t.Fatal(err)
	}
	useSession(t, h, grantee.ID, "203.0.113.221:1")
	code, sharedBody, _ := h.do(http.MethodGet, "/agents/"+agent.ID, "", "203.0.113.221:1", nil)
	if code != http.StatusOK {
		t.Fatalf("grantee GET shared agent = %d", code)
	}
	if strings.Contains(sharedBody, "Save as routine / skill") || strings.Contains(sharedBody, "/threads/"+th.ID+"/save") {
		t.Fatal("shared-bot grantee saw Save as routine / skill button")
	}
	code, _, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"/threads/"+th.ID+"/save", "", "203.0.113.221:1", nil)
	if code != http.StatusNotFound {
		t.Fatalf("grantee GET save thread = %d, want 404", code)
	}
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/threads/"+th.ID+"/save-skill", url.Values{
		"csrf":    {h.csrf},
		"slug":    {"stolen-skill"},
		"summary": {"Should fail"},
		"body":    {"No access."},
	}.Encode(), "203.0.113.221:1", nil)
	if code != http.StatusNotFound {
		t.Fatalf("grantee POST save-skill = %d, want 404", code)
	}

	// Outsider also gets 404 on both GET and POST.
	useSession(t, h, outsider.ID, "203.0.113.222:1")
	code, _, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"/threads/"+th.ID+"/save", "", "203.0.113.222:1", nil)
	if code != http.StatusNotFound {
		t.Fatalf("outsider GET save thread = %d, want 404", code)
	}
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/threads/"+th.ID+"/save-skill", url.Values{
		"csrf":    {h.csrf},
		"slug":    {"outsider-skill"},
		"summary": {"Should fail"},
		"body":    {"No access."},
	}.Encode(), "203.0.113.222:1", nil)
	if code != http.StatusNotFound {
		t.Fatalf("outsider POST save-skill = %d, want 404", code)
	}

	// Restore owner and verify multi-human group thread is rejected with 404.
	useSession(t, h, owner.ID, ip)
	agent2 := seedCaller(t, h, owner, "Helper")
	group, err := h.st.CreateGroup(context.Background(), owner.ID, "Team Room", []string{agent.ID, agent2.ID}, []string{grantee.ID})
	if err != nil {
		t.Fatal(err)
	}
	code, groupBody, _ := h.do(http.MethodGet, "/groups/"+group.ID, "", ip, nil)
	if code != http.StatusOK || strings.Contains(groupBody, "Save as routine / skill") {
		t.Fatalf("group chat unexpectedly showed save button: %d", code)
	}
	code, _, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"/threads/"+group.ID+"/save", "", ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("group thread save = %d, want 404", code)
	}
}

func TestSaveThreadSecretScrubbingSummarizerAndSkillBundle(t *testing.T) {
	clearServerProviderKeys(t)
	h := newHarness(t)
	owner, ownerSecret := h.account("st-scrub@example.com", "Ada", "correct-horse-1")
	ip := "203.0.113.223:1"
	h.login("st-scrub@example.com", "correct-horse-1", ownerSecret, ip, false)
	agent := seedCaller(t, h, owner, "Scout")
	th, err := h.st.DMThread(context.Background(), owner.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	rawSecret1 := "sk-proj-demoSecretValue1234567890"
	rawSecret2 := "ghp_demoGitHubToken9876543210abcd"
	if _, err := h.st.CreateMessage(context.Background(), owner.ID, th.ID, "user", owner.ID, "Audit our release tags using "+rawSecret1+" and Bearer "+rawSecret2); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateMessage(context.Background(), owner.ID, th.ID, "agent", agent.ID, "Audited all tags and summarized checksums."); err != nil {
		t.Fatal(err)
	}

	// 1. Safe local fallback (no model key) scrubs secrets before drafting.
	code, body, _ := h.do(http.MethodGet, "/agents/"+agent.ID+"/threads/"+th.ID+"/save?mode=routine", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("GET save routine fallback = %d", code)
	}
	if strings.Contains(body, rawSecret1) || strings.Contains(body, rawSecret2) {
		t.Fatal("raw secret leaked into routine draft")
	}
	if !strings.Contains(body, "Secret-shaped tokens were scrubbed") || !strings.Contains(body, "Drafted locally") {
		t.Fatal("missing scrub or fallback banner")
	}

	// 2. Model summarizer receives scrubbed transcript and populates draft.
	fake := &fakeThreadSummarizer{
		sum: ThreadSummary{
			RoutineName:    "Weekly release audit",
			TriggerKind:    store.TriggerSchedule,
			Cron:           "0 9 * * 1",
			RoutinePrompt:  "Verify latest release tags and checksums.",
			ApprovalPolicy: store.ApprovalDeny,
			SkillSlug:      "release-audit",
			SkillSummary:   "Audit release tags and checksums safely.",
			SkillBody:      "## Steps\n\n1. Check tags.\n2. Verify checksums.",
			UsedModel:      true,
		},
	}
	h.srv.SetThreadSummarizer(fake)
	code, skillPage, _ := h.do(http.MethodGet, "/agents/"+agent.ID+"/threads/"+th.ID+"/save?mode=skill", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("GET save skill = %d", code)
	}
	if strings.Contains(fake.gotTranscript, rawSecret1) || strings.Contains(fake.gotTranscript, rawSecret2) {
		t.Fatal("raw secret was sent to summarizer")
	}
	if !strings.Contains(skillPage, `value="release-audit"`) || !strings.Contains(skillPage, "Drafted from this thread using your configured model.") {
		t.Fatalf("model summary not reflected in skill page")
	}

	// 3. Invalid slug (built-in collision or traversal) returns 400.
	code, badBody, _ := h.do(http.MethodPost, "/agents/"+agent.ID+"/threads/"+th.ID+"/save-skill", url.Values{
		"csrf":    {h.csrf},
		"slug":    {"docs"},
		"summary": {"Collision"},
		"body":    {"Should be rejected."},
	}.Encode(), ip, nil)
	if code != http.StatusBadRequest || !strings.Contains(badBody, "lowercase slug") {
		t.Fatalf("built-in slug collision = %d", code)
	}

	// 4. Valid save writes validated SKILL.md into bundle extras and registers in agent.yaml.
	code, _, hdr := h.do(http.MethodPost, "/agents/"+agent.ID+"/threads/"+th.ID+"/save-skill", url.Values{
		"csrf":    {h.csrf},
		"slug":    {"release-audit"},
		"summary": {"Audit release tags and checksums."},
		"body":    {"## Steps\n\n1. Inspect tags.\n2. Never use " + rawSecret1},
	}.Encode(), ip, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=skill_saved") {
		t.Fatalf("POST save-skill = %d loc=%q", code, hdr.Get("Location"))
	}
	b, err := h.st.LatestBundle(context.Background(), owner.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	skillPath, _ := bundle.CustomSkillFile("release-audit")
	savedMD := b.Extras[skillPath]
	if savedMD == "" || !strings.Contains(savedMD, "name: release-audit") || !strings.Contains(savedMD, "Inspect tags.") {
		t.Fatalf("saved SKILL.md missing or malformed: %q", savedMD)
	}
	if strings.Contains(savedMD, rawSecret1) {
		t.Fatal("raw secret persisted in saved SKILL.md")
	}
	if !strings.Contains(b.YAML, "path: skills/release-audit") {
		t.Fatalf("custom skill not registered in agent.yaml:\n%s", b.YAML)
	}
	// Bundle archives cleanly for guest install.
	if _, _, err := bundle.ArchiveFiles(b.YAML, b.Instructions, b.Extras); err != nil {
		t.Fatalf("ArchiveFiles failed with custom skill: %v", err)
	}
}
