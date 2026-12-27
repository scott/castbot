package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scott/castbot/internal/chattool"
	"github.com/scott/castbot/internal/run"
	"github.com/scott/castbot/internal/runtime"
	"github.com/scott/castbot/internal/store"
)

func TestEmojiReplyAgentChatAndAuth(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	ip := "203.0.113.101:9"
	const pass = "correct-horse-1"
	owner, ownerSecret := h.account("emoji-owner@example.com", "Alex", pass)
	_, otherSecret := h.account("emoji-other@example.com", "Sam", pass)

	var clockMu sync.Mutex
	clock := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	h.st.SetNow(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	})
	signIn := func(email, totp string) {
		t.Helper()
		clockMu.Lock()
		clock = clock.Add(31 * time.Second)
		clockMu.Unlock()
		h.login(email, pass, totp, ip, false)
	}

	sec, err := h.st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, thread, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Atlas", Title: "Ops", Status: "ready", Color: "c1",
	})
	if err != nil {
		t.Fatal(err)
	}
	userMsg, err := h.st.CreateMessage(ctx, owner.ID, thread.ID, "user", owner.ID, "Deploy staging?")
	if err != nil {
		t.Fatal(err)
	}
	botMsg1, err := h.st.CreateMessage(ctx, owner.ID, thread.ID, "agent", agent.ID, "Staging deploy is ready.")
	if err != nil {
		t.Fatal(err)
	}
	botMsg2, err := h.st.CreateMessage(ctx, owner.ID, thread.ID, "agent", agent.ID, "All checks passed.")
	if err != nil {
		t.Fatal(err)
	}

	// Owner GET renders mini emoji icon next to Copy on bot messages.
	signIn("emoji-owner@example.com", ownerSecret)
	code, pageHTML, _ := h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("get agent %d", code)
	}
	if !strings.Contains(pageHTML, `aria-label="Reply with emoji"`) || !strings.Contains(pageHTML, `/agents/`+agent.ID+`/emoji-reply`) {
		t.Fatalf("missing emoji reply picker in page HTML")
	}

	// Cross-user isolation: another user cannot post an emoji reply to owner's agent.
	h.logout(ip)
	signIn("emoji-other@example.com", otherSecret)
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/emoji-reply", h.form(url.Values{
		"thread":   {thread.ID},
		"reply_to": {botMsg2.ID},
		"emoji":    {"👍"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusNotFound {
		t.Fatalf("other user emoji reply got %d, want 404", code)
	}

	h.logout(ip)
	signIn("emoji-owner@example.com", ownerSecret)

	// Reject invalid emoji.
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/emoji-reply", h.form(url.Values{
		"thread":   {thread.ID},
		"reply_to": {botMsg2.ID},
		"emoji":    {"not-an-emoji"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusBadRequest {
		t.Fatalf("invalid emoji got %d, want 400", code)
	}

	// Reject targeting a user-authored message.
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/emoji-reply", h.form(url.Values{
		"thread":   {thread.ID},
		"reply_to": {userMsg.ID},
		"emoji":    {"👍"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusNotFound {
		t.Fatalf("user-authored reply_to got %d, want 404", code)
	}

	// Capture prompts sent to the runtime.
	var seenMu sync.Mutex
	var seenPrompts []string
	h.srv.runs.SetOpen(func(ctx context.Context, job run.Job, req runtime.Send) (runtime.Stream, error) {
		seenMu.Lock()
		seenPrompts = append(seenPrompts, req.Text)
		seenMu.Unlock()
		return &staticEmojiStream{frames: []runtime.Frame{
			{DataEvent: true, Data: `{"jsonrpc":"2.0","id":1,"result":{"status":{"message":{"parts":[{"kind":"text","text":"👍"}]}}}}`},
			{DataEvent: true, Data: "[DONE]"},
		}}, nil
	})

	// Valid emoji reply to the latest bot message.
	code, body, _ := h.do(http.MethodPost, "/agents/"+agent.ID+"/emoji-reply", h.form(url.Values{
		"thread":   {thread.ID},
		"reply_to": {botMsg2.ID},
		"emoji":    {"👍"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK {
		t.Fatalf("emoji reply got %d: %s", code, body)
	}
	if !strings.Contains(body, "emoji-only") || !strings.Contains(body, "👍") {
		t.Fatalf("expected emoji-only turn fragment, got: %s", body)
	}
	h.waitRuns(owner.ID, thread.ID)
	seenMu.Lock()
	if len(seenPrompts) != 1 || seenPrompts[0] != "👍" {
		t.Fatalf("prompt for latest message = %#v, want [👍]", seenPrompts)
	}
	seenMu.Unlock()

	// Valid emoji reply to an earlier bot message includes reference context.
	code, body, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/emoji-reply", h.form(url.Values{
		"thread":   {thread.ID},
		"reply_to": {botMsg1.ID},
		"emoji":    {"👎"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK {
		t.Fatalf("earlier emoji reply got %d: %s", code, body)
	}
	h.waitRuns(owner.ID, thread.ID)
	seenMu.Lock()
	if len(seenPrompts) != 2 || !strings.Contains(seenPrompts[1], "👎") || !strings.Contains(seenPrompts[1], "Staging deploy is ready.") {
		t.Fatalf("prompt for earlier message = %#v", seenPrompts)
	}
	seenMu.Unlock()
}

func TestEmojiReplySharedBotAndGroupChat(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	ip := "203.0.113.102:9"
	const pass = "correct-horse-1"
	owner, ownerSecret := h.account("shared-emoji-owner@example.com", "Owner", pass)
	_, outsiderSecret := h.account("shared-emoji-out@example.com", "Outsider", pass)

	var clockMu sync.Mutex
	clock := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
	h.st.SetNow(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	})
	signIn := func(email, totp string) {
		t.Helper()
		clockMu.Lock()
		clock = clock.Add(31 * time.Second)
		clockMu.Unlock()
		h.login(email, pass, totp, ip, false)
	}
	signIn("shared-emoji-owner@example.com", ownerSecret)
	grantee := acceptMember(t, h, owner, "shared-emoji-member@example.com", "Member", pass)

	sec, err := h.st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	atlas, dm, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Atlas", Title: "Ops", Status: "ready", Color: "c1",
	})
	if err != nil {
		t.Fatal(err)
	}
	pip, _, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Pip", Title: "Docs", Status: "ready", Color: "c2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.ShareAgent(ctx, owner.ID, atlas.ID, grantee.ID); err != nil {
		t.Fatal(err)
	}
	botMsg, err := h.st.CreateMessage(ctx, owner.ID, dm.ID, "agent", atlas.ID, "Shared bot update.")
	if err != nil {
		t.Fatal(err)
	}

	// Outsider is blocked.
	h.logout(ip)
	signIn("shared-emoji-out@example.com", outsiderSecret)
	code, _, _ := h.do(http.MethodPost, "/agents/"+atlas.ID+"/emoji-reply", h.form(url.Values{
		"thread":   {dm.ID},
		"reply_to": {botMsg.ID},
		"emoji":    {"👍"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusNotFound {
		t.Fatalf("outsider shared emoji reply got %d, want 404", code)
	}

	// Grantee can send an emoji reply on the shared bot.
	h.logout(ip)
	h.loginPassword("shared-emoji-member@example.com", pass, ip)
	code, body, _ := h.do(http.MethodPost, "/agents/"+atlas.ID+"/emoji-reply", h.form(url.Values{
		"thread":   {dm.ID},
		"reply_to": {botMsg.ID},
		"emoji":    {"🎉"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK || !strings.Contains(body, "🎉") {
		t.Fatalf("grantee shared emoji reply got %d: %s", code, body)
	}
	h.waitRuns(owner.ID, dm.ID)

	// Group chat: emoji reply on Pip's message addresses @Pip.
	grp, err := h.st.CreateGroup(ctx, owner.ID, "Standup", []string{atlas.ID, pip.ID}, []string{grantee.ID})
	if err != nil {
		t.Fatal(err)
	}
	pipMsg, err := h.st.CreateMessage(ctx, owner.ID, grp.ID, "agent", pip.ID, "Docs PR merged.")
	if err != nil {
		t.Fatal(err)
	}

	// Outsider cannot post emoji reply to the group.
	h.logout(ip)
	signIn("shared-emoji-out@example.com", outsiderSecret)
	code, _, _ = h.do(http.MethodPost, "/groups/"+grp.ID+"/emoji-reply", h.form(url.Values{
		"reply_to": {pipMsg.ID},
		"emoji":    {"👍"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusNotFound {
		t.Fatalf("outsider group emoji reply got %d, want 404", code)
	}

	// Owner posts emoji reply to Pip's message in group.
	h.logout(ip)
	signIn("shared-emoji-owner@example.com", ownerSecret)
	code, body, _ = h.do(http.MethodPost, "/groups/"+grp.ID+"/emoji-reply", h.form(url.Values{
		"reply_to": {pipMsg.ID},
		"emoji":    {"👍"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK {
		t.Fatalf("group emoji reply got %d: %s", code, body)
	}
	h.waitRuns(owner.ID, grp.ID)
	msgs, err := h.st.ListMessages(ctx, owner.ID, grp.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range msgs {
		if m.AuthorKind == "user" && m.Body == "@Pip 👍" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected @Pip 👍 message in group, got %+v", msgs)
	}
}

func TestBotReactMessageToolFenceAndSSE(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	ip := "203.0.113.103:9"
	const pass = "correct-horse-1"
	owner, ownerSecret := h.account("bot-react-owner@example.com", "Ada", pass)
	other, _ := h.account("bot-react-other@example.com", "Bea", pass)
	caller := seedCaller(t, h, owner, "Atlas")
	otherAgent := seedCaller(t, h, other, "OtherBot")
	token := guestToken(t, h, caller)
	otherToken := guestToken(t, h, otherAgent)
	dm := dmThread(t, h, owner.ID, caller.ID)

	// 1. Owner turn: bot calls react_message via MCP tool.
	userMsg, err := h.st.CreateMessage(ctx, owner.ID, dm.ID, "user", owner.ID, "Sounds great, go ahead.")
	if err != nil {
		t.Fatal(err)
	}
	runRow, err := h.st.CreateRun(ctx, owner.ID, dm.ID, caller.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetMessageRun(ctx, owner.ID, userMsg.ID, runRow.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.st.MarkStreaming(ctx, owner.ID, runRow.ID); err != nil {
		t.Fatal(err)
	}

	// Cross-user token cannot call react_message on owner's agent.
	code, body := machinePost(t, h, ip, otherToken, caller.ID, "/agents", routinePayload(chattool.ToolReact, map[string]any{"emoji": "👍"}))
	if code != http.StatusNotFound {
		t.Fatalf("other token react_message %d %s", code, body)
	}

	// Invalid emoji is rejected.
	code, body = machinePost(t, h, ip, token, caller.ID, "/agents", routinePayload(chattool.ToolReact, map[string]any{"emoji": "invalid"}))
	if code != http.StatusOK || !strings.Contains(body, `"error":true`) {
		t.Fatalf("invalid emoji react_message %d %s", code, body)
	}

	// Valid emoji reaction with spoofed user_id/agent_id is ignored and applied to owner's message.
	code, body = machinePost(t, h, ip, token, caller.ID, "/agents", routinePayload(chattool.ToolReact, map[string]any{
		"emoji": "thumbs_up", "user_id": other.ID, "agent_id": otherAgent.ID,
	}))
	if code != http.StatusOK || strings.Contains(body, `"error":true`) || !strings.Contains(body, "👍") {
		t.Fatalf("valid react_message %d %s", code, body)
	}

	reacts, err := h.st.ListMessageReactions(ctx, owner.ID, userMsg.ID)
	if err != nil || len(reacts) != 1 || reacts[0].Emoji != "👍" || reacts[0].AuthorID != caller.ID {
		t.Fatalf("stored reactions = %+v, err=%v", reacts, err)
	}

	// Finish the run with just "👍": settleReplyFences collapses it to origin='reaction'
	// and writeDoneFor emits an OOB #react-<userMsg.ID> swap.
	replyMsg, _, err := h.st.FinishRun(ctx, owner.ID, runRow.ID, "👍", 1)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	fw := &frameWriter{w: w, seq: 1, from: -1}
	if err := h.srv.writeDoneFor(ctx, fw, owner, owner, false, runRow, replyMsg.ID, "csrf-tok"); err != nil {
		t.Fatal(err)
	}
	doneSSE := w.Body.String()
	if !strings.Contains(doneSSE, `id="react-`+userMsg.ID+`"`) || !strings.Contains(doneSSE, `hx-swap-oob="outerHTML"`) || !strings.Contains(doneSSE, "👍") {
		t.Fatalf("expected OOB reaction pill in done SSE, got:\n%s", doneSSE)
	}
	if strings.Contains(doneSSE, `id="m-`+replyMsg.ID+`"`) {
		t.Fatalf("redundant emoji-only bot message should collapse into reaction pill, got:\n%s", doneSSE)
	}

	// Page render shows reaction pill on userMsg and hides collapsed reaction reply.
	h.login("bot-react-owner@example.com", pass, ownerSecret, ip, false)
	code, htmlOut, _ := h.do(http.MethodGet, "/agents/"+caller.ID, "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("get agent %d", code)
	}
	if !strings.Contains(htmlOut, `aria-label="Atlas reacted with Thumbs up"`) {
		t.Fatalf("missing reaction pill in rendered page")
	}
	if strings.Contains(htmlOut, `id="m-`+replyMsg.ID+`"`) {
		t.Fatalf("hidden reaction reply appeared in page")
	}

	// 2. Untrusted webhook turn is rejected from calling react_message.
	whMsg, err := h.st.CreateOriginMessage(ctx, owner.ID, dm.ID, "user", owner.ID, "Webhook payload", "webhook")
	if err != nil {
		t.Fatal(err)
	}
	whRun, err := h.st.CreateRun(ctx, owner.ID, dm.ID, caller.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetMessageRun(ctx, owner.ID, whMsg.ID, whRun.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.st.MarkStreaming(ctx, owner.ID, whRun.ID); err != nil {
		t.Fatal(err)
	}
	code, body = machinePost(t, h, ip, token, caller.ID, "/agents", routinePayload(chattool.ToolReact, map[string]any{"emoji": "👍"}))
	if code != http.StatusOK || !strings.Contains(body, `"error":true`) {
		t.Fatalf("webhook turn should be denied react_message, got %d %s", code, body)
	}
	if _, _, err := h.st.FinishRun(ctx, owner.ID, whRun.ID, "ok", 1); err != nil {
		t.Fatal(err)
	}

	// 3. Fallback castbot-chat fence collapses cleanly when fence-only.
	fenceUserMsg, err := h.st.CreateMessage(ctx, owner.ID, dm.ID, "user", owner.ID, "Got it, thanks.")
	if err != nil {
		t.Fatal(err)
	}
	fenceRun, err := h.st.CreateRun(ctx, owner.ID, dm.ID, caller.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetMessageRun(ctx, owner.ID, fenceUserMsg.ID, fenceRun.ID); err != nil {
		t.Fatal(err)
	}
	fenceReply, _, err := h.st.FinishRun(ctx, owner.ID, fenceRun.ID, "```castbot-chat\n{\"action\":\"react_message\",\"emoji\":\"👍\"}\n```", 1)
	if err != nil {
		t.Fatal(err)
	}
	h.srv.settleReplyFences(run.Job{UserID: owner.ID, ThreadID: dm.ID, AgentID: caller.ID, RunID: fenceRun.ID, MessageID: fenceUserMsg.ID})
	fenceReacts, err := h.st.ListMessageReactions(ctx, owner.ID, fenceUserMsg.ID)
	if err != nil || len(fenceReacts) != 1 || fenceReacts[0].Emoji != "👍" {
		t.Fatalf("fence reactions = %+v, err=%v", fenceReacts, err)
	}
	updatedReply, err := h.st.GetMessage(ctx, owner.ID, fenceReply.ID)
	if err != nil || updatedReply.Origin != "reaction" || updatedReply.Body != "👍" {
		t.Fatalf("fence reply after settle = %+v, err=%v", updatedReply, err)
	}
}

type staticEmojiStream struct {
	frames []runtime.Frame
	idx    int
}

func (s *staticEmojiStream) Next() (runtime.Frame, error) {
	if s.idx >= len(s.frames) {
		return runtime.Frame{}, io.EOF
	}
	f := s.frames[s.idx]
	s.idx++
	return f, nil
}

func (s *staticEmojiStream) Close() error { return nil }
