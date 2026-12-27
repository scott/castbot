package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"html/template"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/scott/castbot/internal/chattool"
	"github.com/scott/castbot/internal/md"
	"github.com/scott/castbot/internal/store"
	"github.com/scott/castbot/internal/turn"
)

func fillMessage(v *msgView) {
	switch v.Author {
	case "user":
		if v.Prompt {
			return
		}
		v.HTML = template.HTML(md.LinkPlain(v.Text))
		if len(v.Chips) == 0 && len(v.PathLines) == 0 && chattool.IsSingleEmoji(v.Text) {
			v.EmojiOnly = true
		}
	case "agent":
		v.Copy = base64.StdEncoding.EncodeToString([]byte(v.Body))
		if len(v.Steps) > 0 {
			v.Log = beatsHTML(v.Steps, true)
		}
		if strings.TrimSpace(v.Body) == "" {
			return
		}
		v.HTML = template.HTML(md.Render(v.Body))
		if len(v.Steps) == 0 && v.File == nil && len(v.PageCards) == 0 && chattool.IsSingleEmoji(v.Body) {
			v.EmojiOnly = true
		}
	}
}

type toolFact struct {
	Kind  string
	Label string
	Open  bool
}

func parseTool(payload string) toolFact {
	var p struct {
		Kind   string `json:"kind"`
		Tool   string `json:"tool"`
		Name   string `json:"name"`
		Label  string `json:"label"`
		Title  string `json:"title"`
		Status string `json:"status"`
		Open   *bool  `json:"open"`
	}
	if json.Unmarshal([]byte(payload), &p) != nil {
		return toolFact{}
	}
	kind := firstText(p.Kind, p.Tool, p.Name)
	label := firstText(p.Label, p.Title, kind)
	open := true
	if p.Open != nil {
		open = *p.Open
	}
	switch strings.ToLower(strings.TrimSpace(p.Status)) {
	case "done", "ok", "finished", "closed", "complete":
		open = false
	case "run", "running", "open", "start", "started":
		open = true
	}
	return toolFact{Kind: kind, Label: label, Open: open}
}

func firstText(parts ...string) string {
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			return part
		}
	}
	return ""
}

func machinePhaseFromState(state string) string {
	switch state {
	case "paused":
		return "paused"
	case "creating", "starting", "provisioning":
		return "starting"
	default:
		return ""
	}
}

func (s *Server) machinePhase(ctx context.Context, userID, agentID string) string {
	vm, err := s.store.LiveVM(ctx, userID, agentID)
	if err != nil {
		return ""
	}
	return machinePhaseFromState(vm.State)
}

func (s *Server) activityFor(ctx context.Context, userID string, row store.Run, text string, tool toolFact, pending bool) activityOut {
	return s.activityForPhase(row, text, tool, pending, s.machinePhase(ctx, userID, row.AgentID))
}

func (s *Server) activityForPhase(row store.Run, text string, tool toolFact, pending bool, machine string) activityOut {
	in := activityIn{
		Status:          row.Status,
		HasText:         strings.TrimSpace(text) != "",
		PendingApproval: pending || row.Status == "waiting_approval",
		Machine:         machine,
	}
	if tool.Open && tool.Kind != "" {
		in.ToolKind = tool.Kind
	}
	out := decideActivity(in)
	if out.HideThread {
		return out
	}
	shown := dwellLabel(row.ID, out.Label, s.store.Now())
	if shown != out.Label {
		out.Label = shown
		out.Mode = modeFor(shown)
		out.Hint = ""
	}
	return out
}

func modeFor(label string) string {
	switch label {
	case "Waiting for approval":
		return "held"
	case "Reconnecting":
		return "slow"
	default:
		return ""
	}
}

var dwells = struct {
	mu sync.Mutex
	m  map[string]*labelDwell
}{m: map[string]*labelDwell{}}

func dwellLabel(runID, label string, now time.Time) string {
	dwells.mu.Lock()
	defer dwells.mu.Unlock()
	d := dwells.m[runID]
	if d == nil {
		d = &labelDwell{}
		dwells.m[runID] = d
	}
	return d.next(label, now)
}

func clearDwell(runID string) {
	dwells.mu.Lock()
	delete(dwells.m, runID)
	dwells.mu.Unlock()
}

func (s *Server) paintLive(ctx context.Context, user store.User, row store.Run, agent agentView, csrf string) liveView {
	events, err := s.store.ListRunEvents(ctx, user.ID, row.ID, 0)
	if err != nil {
		events = nil
	}
	text, last, tools, fact, errText := foldRun(events)
	if errText == "" {
		errText = row.Error
	}
	flush := row.Status == "failed" || row.Status == "stopped" || row.Status == "done"
	beats, answer := speakFrom(events, flush)
	closed, tail := md.Split(answer)
	var blocks strings.Builder
	for _, block := range closed {
		blocks.WriteString(md.Render(block.Raw))
	}
	pending := row.Status == "waiting_approval"
	out := s.activityFor(ctx, user.ID, row, text, fact, pending)
	elapsed := ""
	if started, perr := time.Parse(time.RFC3339, row.StartedAt); perr == nil {
		elapsed, _ = formatElapsed(s.store.Now().Sub(started))
	}
	inner := ""
	if strings.TrimSpace(tail.Raw) != "" {
		inner = md.RenderTail(tail)
	}
	if out.HideThread {
		if inner == "" && strings.TrimSpace(text) != "" {
			inner = `<span class="caret" aria-hidden="true"></span>`
		}
	} else {
		inner = strings.ReplaceAll(inner, `<span class="caret" aria-hidden="true"></span>`, "")
	}
	calm := calmFor(agent.Name, errText, strings.TrimSpace(text) != "")
	stopID := s.stopTarget(ctx, user.ID, row)
	var renderedHTML template.HTML
	if row.Status == "failed" {
		renderedHTML = template.HTML(md.Render(answer))
	}
	return liveView{
		RunID: row.ID, Color: agent.Color, Letter: agent.Letter, CSRF: csrf,
		AgentID: agent.ID, AgentName: agent.Name, After: last,
		Text: answer, Error: errText,
		HTML:      renderedHTML,
		Blocks:    template.HTML(blocks.String()),
		Tail:      template.HTML(tailWrap(row.ID, inner)),
		Act:       template.HTML(actSlotHTML(row.ID, actRowHTML(out, elapsed, stopID, csrf), actHidden(out, stopID))),
		Tools:     template.HTML(tools),
		Log:       beatsHTML(beats, flush),
		CalmTitle: calm.Title, CalmLine: calm.Line, CalmRetry: calm.Retry, CalmSecond: calm.Second,
		CalmWake: calm.Wake,
	}
}

// speakFrom cuts progress lines out of the text events.
// flush keeps a token that was still waiting for the next chunk.
func speakFrom(events []store.RunEvent, flush bool) (beats []string, answer string) {
	var sp turn.Splitter
	for _, ev := range events {
		if ev.Kind != "text" {
			continue
		}
		var payload struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(ev.Payload), &payload) == nil {
			sp.Add(payload.Text)
		}
	}
	if flush {
		sp.Flush()
	}
	return sp.Beats(), sp.Answer()
}

// beatsHTML is the progress log. A finished reply collapses obvious thinking
// and keeps useful narration or markdown visible above the answer.
func beatsHTML(lines []string, done bool) template.HTML {
	var shown []string
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			shown = append(shown, line)
		}
	}
	if len(shown) == 0 {
		return ""
	}
	var b strings.Builder
	var thinking []string
	flushThinking := func() {
		if len(thinking) == 0 {
			return
		}
		if done {
			b.WriteString(`<details class="step-log"><summary>`)
			if len(thinking) == 1 {
				b.WriteString("1 step")
			} else {
				b.WriteString(strconv.Itoa(len(thinking)))
				b.WriteString(" steps")
			}
			b.WriteString(`</summary>`)
		}
		b.WriteString(`<ol class="beats"`)
		if !done {
			b.WriteString(` aria-label="Progress"`)
		}
		b.WriteString(`>`)
		for _, line := range thinking {
			b.WriteString(`<li>`)
			b.WriteString(html.EscapeString(strings.Join(strings.Fields(line), " ")))
			b.WriteString(`</li>`)
		}
		b.WriteString(`</ol>`)
		if done {
			b.WriteString(`</details>`)
		}
		thinking = thinking[:0]
	}
	for _, line := range shown {
		// Markdown is never collapsed, even mid-stream.
		if !turn.HasMarkup(line) && turn.Thinking(line) {
			thinking = append(thinking, line)
			continue
		}
		flushThinking()
		writeBeatNote(&b, line)
	}
	flushThinking()
	return template.HTML(b.String())
}

func writeBeatNote(b *strings.Builder, line string) {
	raw := turn.RestoreMarkup(line)
	if turn.HasMarkup(raw) || len(strings.TrimSpace(raw)) > 120 {
		b.WriteString(`<div class="md beat-note">`)
		b.WriteString(md.Render(raw))
		b.WriteString(`</div>`)
		return
	}
	b.WriteString(`<p class="beat-note-line">`)
	b.WriteString(html.EscapeString(strings.Join(strings.Fields(raw), " ")))
	b.WriteString(`</p>`)
}

func foldRun(events []store.RunEvent) (text string, last int, tools string, fact toolFact, errText string) {
	var b strings.Builder
	var rows []string
	for _, ev := range events {
		if ev.Seq > last {
			last = ev.Seq
		}
		switch ev.Kind {
		case "text":
			var payload struct {
				Text string `json:"text"`
			}
			if json.Unmarshal([]byte(ev.Payload), &payload) == nil {
				b.WriteString(payload.Text)
			}
		case "tool":
			got := parseTool(ev.Payload)
			if got.Kind == "" {
				continue
			}
			fact = got
			rows = append(rows, toolRowHTML(got))
		case "error":
			var payload struct {
				Message string `json:"message"`
			}
			if json.Unmarshal([]byte(ev.Payload), &payload) == nil && payload.Message != "" {
				errText = payload.Message
			}
		}
	}
	return b.String(), last, strings.Join(rows, ""), fact, errText
}

func toolRowHTML(fact toolFact) string {
	state := "Done"
	cls := "ok"
	if fact.Open {
		state = "Running"
		cls = "run"
	}
	kind := fact.Kind
	if kind == "" {
		kind = "tool"
	}
	return `<div class="tool"><span class="tn">` + html.EscapeString(kind) + `</span><span class="ta">` + html.EscapeString(fact.Label) + `</span><span class="ts ` + cls + `">` + state + `</span></div>`
}

func (s *Server) decorateAgent(ctx context.Context, userID string, v *agentView, row store.OpenRun, has bool) {
	s.decorateAgentWithVM(ctx, userID, v, row, has, nil)
}

func (s *Server) decorateAgentWithVM(ctx context.Context, userID string, v *agentView, row store.OpenRun, has bool, liveVMs map[string]store.VMSummary) {
	if v.SubClass == "err" {
		return
	}
	if v.Approvals > 0 {
		if v.Shared {
			// The pin label stays in Sub so the open-chat header can read it.
			// The sidebar shows this line through ActSub.
			v.ActSub = template.HTML(html.EscapeString(joinDot(v.Title, "needs you")))
			v.SubClass = ""
			return
		}
		v.Sub = joinDot(v.Title, "needs you")
		v.SubClass = ""
		v.ActSub = ""
		return
	}
	if !has || s.isGreetRun(row.ID) {
		return
	}
	fact := parseTool(row.ToolPayload)
	seen := ""
	if row.HasText {
		seen = "x"
	}
	var out activityOut
	if liveVMs != nil {
		phase := ""
		if vm, ok := liveVMs[row.AgentID]; ok {
			phase = machinePhaseFromState(vm.State)
		}
		out = s.activityForPhase(row.Run, seen, fact, row.Status == "waiting_approval", phase)
	} else {
		out = s.activityFor(ctx, userID, row.Run, seen, fact, row.Status == "waiting_approval")
	}
	v.ActSub = sidebarActHTML(out)
	// A shared card's Sub is "Pinned" or "Shared". Activity stays in ActSub.
	if !v.Shared {
		v.Sub = out.Label
	}
	v.SubClass = "act-sub"
	if out.Label == "Waking up" {
		v.ChipClass = "start"
		v.ChipLabel = "Waking"
		v.Dot = "start"
	}
}

func sideSpan(v agentView, oob bool) string {
	var b strings.Builder
	b.WriteString(`<span id="ag-sub-`)
	b.WriteString(html.EscapeString(v.ID))
	b.WriteString(`" class="sub`)
	if v.SubClass != "" {
		b.WriteString(" ")
		b.WriteString(html.EscapeString(v.SubClass))
	}
	b.WriteString(`"`)
	if oob {
		b.WriteString(` hx-swap-oob="outerHTML"`)
	}
	b.WriteString(`>`)
	if v.ActSub != "" {
		b.WriteString(string(v.ActSub))
	} else {
		b.WriteString(html.EscapeString(v.Sub))
	}
	b.WriteString(`</span>`)
	return b.String()
}

func (s *Server) sideOOB(ctx context.Context, user store.User, agentID string) string {
	agent, err := s.store.GetAgent(ctx, user.ID, agentID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return ""
		}
		cards, cerr := s.store.ListSharedAgents(ctx, user.ID)
		if cerr != nil {
			return ""
		}
		for _, card := range cards {
			if card.ID != agentID {
				continue
			}
			return sideSpan(s.paintSharedCard(ctx, card, false, userLocation(user.Timezone)), true)
		}
		return ""
	}
	v := s.paintAgent(ctx, user.ID, agent, false, userLocation(user.Timezone))
	var row store.OpenRun
	has := false
	if rows, err := s.store.ListOpenRuns(ctx, user.ID); err == nil {
		for _, item := range rows {
			if item.AgentID == agentID {
				row = item
				has = true
			}
		}
	}
	s.decorateAgent(ctx, user.ID, &v, row, has)
	return sideSpan(v, true)
}

// paintSharedCard labels a grant from the viewer's place row.
// Activity uses the owner's primary chat only, so a routine run does not mark the card.
func (s *Server) paintSharedCard(ctx context.Context, card store.SharedAgent, on bool, loc *time.Location) agentView {
	row, ok := s.dmOpenRun(ctx, card.UserID, card.ID)
	return s.paintSharedCardWithRun(ctx, card, on, loc, row, ok)
}

func (s *Server) paintSharedCardWithRun(ctx context.Context, card store.SharedAgent, on bool, loc *time.Location, row store.OpenRun, hasOpen bool) agentView {
	view := presentAgent(card.Agent, on, loc)
	view.Shared = true
	view.Sub = "Shared"
	if card.Pinned {
		view.Sub = "Pinned"
	}
	view.SubClass = ""
	view.ActSub = ""
	if hasOpen && !s.isGreetRun(row.ID) {
		s.decorateAgent(ctx, card.UserID, &view, row, true)
	}
	return view
}

func (s *Server) dmOpenRun(ctx context.Context, ownerID, agentID string) (store.OpenRun, bool) {
	dm, err := s.store.DMThread(ctx, ownerID, agentID)
	if err != nil {
		return store.OpenRun{}, false
	}
	rows, err := s.store.ListOpenRuns(ctx, ownerID)
	if err != nil {
		return store.OpenRun{}, false
	}
	var found store.OpenRun
	ok := false
	for _, row := range rows {
		if row.AgentID == agentID && row.ThreadID == dm.ID {
			found = row
			ok = true
		}
	}
	return found, ok
}
