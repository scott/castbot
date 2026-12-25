package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/scott/castbot/internal/bundle"
	"github.com/scott/castbot/internal/castcfg"
	"github.com/scott/castbot/internal/cron"
	"github.com/scott/castbot/internal/store"
)

const (
	saveThreadSummarizeTimeout = 12 * time.Second
	maxCustomSkillBodyBytes    = 32 << 10
	maxCustomSkillSummaryRunes = 200
)

// ThreadSummary is the structured draft produced from a completed owner thread.
type ThreadSummary struct {
	RoutineName     string `json:"routine_name"`
	TriggerKind     string `json:"trigger_kind"`
	Cron            string `json:"cron"`
	RoutinePrompt   string `json:"routine_prompt"`
	ApprovalPolicy  string `json:"approval_policy"`
	SkillSlug       string `json:"skill_slug"`
	SkillSummary    string `json:"skill_summary"`
	SkillBody       string `json:"skill_body"`
	UsedModel       bool   `json:"-"`
	SecretsScrubbed bool   `json:"-"`
}

// ThreadSummarizer summarizes a scrubbed thread transcript into a routine and
// skill draft. Tests can inject a fake via Server.SetThreadSummarizer.
type ThreadSummarizer interface {
	SummarizeThread(ctx context.Context, userID, model, agentName, transcript string) (ThreadSummary, error)
}

// SetThreadSummarizer replaces the thread summarizer used by Save as routine / skill.
func (s *Server) SetThreadSummarizer(sum ThreadSummarizer) {
	s.mu.Lock()
	s.threadSum = sum
	s.mu.Unlock()
}

type saveThreadView struct {
	AgentID         string
	AgentName       string
	ThreadID        string
	BackHref        string
	Mode            string
	RoutineTabHref  string
	SkillTabHref    string
	Notice          string
	Err             string
	SecretsScrubbed bool
	UsedModel       bool
	// Routine draft fields
	RoutineAction   string
	PreviewURL      string
	RoutineName     string
	TriggerSchedule bool
	TriggerWebhook  bool
	TriggerBoth     bool
	HideSchedule    bool
	Cron            string
	Zone            string
	Zones           []cron.Zone
	Presets         []presetChoice
	Preview         routinePreview
	RoutinePrompt   string
	MissedOnce      bool
	MissedSkip      bool
	ApprovalWait    bool
	ApprovalDeny    bool
	// Skill draft fields
	SkillAction  string
	SkillSlug    string
	SkillSummary string
	SkillBody    string
	SavedSkills  []savedSkillItem
}

type savedSkillItem struct {
	Slug, Path, Summary string
}

// canSaveThread reports whether an owner-authored agent thread is completed
// and eligible for "Save as routine / skill". Shared-bot views, group threads,
// multi-human threads, and active streaming runs return false.
func canSaveThread(userID string, current store.Thread, msgs []store.Message, lives []liveView) bool {
	if userID == "" || current.ID == "" || current.Kind == "group" {
		return false
	}
	for _, lv := range lives {
		if !lv.Failed {
			return false
		}
	}
	hasOwnerUser := false
	hasAgentReply := false
	for _, m := range msgs {
		switch m.AuthorKind {
		case "user":
			// Untrusted external origins and non-owner human messages disqualify the thread.
			if m.Origin == "slack" || m.Origin == "telegram" || m.Origin == "webhook" || m.Origin == "email" {
				return false
			}
			if m.AuthorID != "" && m.AuthorID != userID {
				return false
			}
			if strings.TrimSpace(m.Body) != "" {
				hasOwnerUser = true
			}
		case "agent":
			if strings.TrimSpace(m.Body) != "" {
				hasAgentReply = true
			}
		}
	}
	return hasOwnerUser && hasAgentReply
}

func (s *Server) ownerThreadForSave(ctx context.Context, userID, agentID, threadID string) (store.Agent, store.Thread, []store.Message, error) {
	agent, err := s.store.GetAgent(ctx, userID, agentID)
	if err != nil {
		return store.Agent{}, store.Thread{}, nil, err
	}
	th, err := s.store.GetThread(ctx, userID, threadID)
	if err != nil {
		return store.Agent{}, store.Thread{}, nil, err
	}
	if th.AgentID != agent.ID || th.Kind == "group" {
		return store.Agent{}, store.Thread{}, nil, store.ErrNotFound
	}
	msgs, err := s.store.ListMessages(ctx, userID, th.ID)
	if err != nil {
		return store.Agent{}, store.Thread{}, nil, err
	}
	for _, m := range msgs {
		if m.AuthorKind == "user" && m.AuthorID != "" && m.AuthorID != userID {
			return store.Agent{}, store.Thread{}, nil, store.ErrNotFound
		}
	}
	return agent, th, msgs, nil
}

func (s *Server) saveThreadPage(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, th, msgs, err := s.ownerThreadForSave(r.Context(), user.ID, r.PathValue("id"), r.PathValue("thread"))
	if s.missing(w, err) {
		return
	}
	mode := strings.TrimSpace(r.URL.Query().Get("mode"))
	if mode != "skill" {
		mode = "routine"
	}
	transcript, scrubbed := buildScrubbedTranscript(msgs)
	sum := s.summarizeForSave(r.Context(), user.ID, agent, msgs, transcript, scrubbed)
	view := s.buildSaveThreadView(r.Context(), user, agent, th.ID, mode, sum, "")
	s.renderSaveThread(w, r, user, agent, view, http.StatusOK)
}

func (s *Server) saveThreadSkill(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, th, msgs, err := s.ownerThreadForSave(r.Context(), user.ID, r.PathValue("id"), r.PathValue("thread"))
	if s.missing(w, err) {
		return
	}
	slug := strings.ToLower(strings.TrimSpace(r.FormValue("slug")))
	summaryRaw, scrubbed1 := scrubMultilineSecrets(r.FormValue("summary"))
	bodyRaw, scrubbed2 := scrubMultilineSecrets(r.FormValue("body"))
	summary := singleLine(summaryRaw)
	body := strings.TrimSpace(bodyRaw)

	sum := ThreadSummary{
		SkillSlug:       slug,
		SkillSummary:    summary,
		SkillBody:       body,
		SecretsScrubbed: scrubbed1 || scrubbed2,
	}
	if _, ok := bundle.CustomSkillFile(slug); !ok {
		view := s.buildSaveThreadView(r.Context(), user, agent, th.ID, "skill", sum, "Use a lowercase slug (2 to 48 letters, digits, or single hyphens) that does not match a built-in skill.")
		s.renderSaveThread(w, r, user, agent, view, http.StatusBadRequest)
		return
	}
	if summary == "" || utf8.RuneCountInString(summary) > maxCustomSkillSummaryRunes {
		view := s.buildSaveThreadView(r.Context(), user, agent, th.ID, "skill", sum, "Write a short one-line summary (up to 200 characters).")
		s.renderSaveThread(w, r, user, agent, view, http.StatusBadRequest)
		return
	}
	if body == "" || len(body) > maxCustomSkillBodyBytes || strings.ContainsRune(body, '\x00') {
		view := s.buildSaveThreadView(r.Context(), user, agent, th.ID, "skill", sum, "Write the skill instructions (up to 32 KiB, plain text or markdown).")
		s.renderSaveThread(w, r, user, agent, view, http.StatusBadRequest)
		return
	}
	skillPath, _ := bundle.CustomSkillFile(slug)
	skillMD := formatSkillMarkdown(slug, summary, body)

	version, err := s.storeCustomSkillBundle(r.Context(), user.ID, agent, skillPath, slug, summary, skillMD)
	if err != nil {
		_ = msgs
		view := s.buildSaveThreadView(r.Context(), user, agent, th.ID, "skill", sum, "Could not save skill to the agent bundle.")
		s.renderSaveThread(w, r, user, agent, view, http.StatusInternalServerError)
		return
	}
	_, _ = s.applyBundle(r.Context(), user.ID, agent, version)
	dest := "/agents/" + url.PathEscape(agent.ID) + "?thread=" + url.QueryEscape(th.ID) + "&notice=skill_saved"
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func (s *Server) storeCustomSkillBundle(ctx context.Context, userID string, agent store.Agent, skillPath, slug, summary, skillMD string) (string, error) {
	var curYAML, curInst string
	extras := map[string]string{}
	if b, err := s.store.LatestBundle(ctx, userID, agent.ID); err == nil {
		curYAML = b.YAML
		curInst = b.Instructions
		for k, v := range b.Extras {
			extras[k] = v
		}
	} else if errors.Is(err, store.ErrNotFound) {
		model := strings.TrimSpace(agent.Model)
		if model == "" {
			model = defaultModelID()
		}
		curYAML = "name: " + agent.Name + "\nbrain:\n  model: " + model + "\n"
		curInst = "You are " + agent.Name + ".\n"
	} else {
		return "", err
	}
	extras[skillPath] = skillMD
	updatedYAML := registerCustomSkillYAML(curYAML, slug, summary)
	stamp := s.store.Now().UTC().Format("20060102150405.000000000")
	version := stamp + "-skill-" + slug
	if _, err := s.store.PutBundleFiles(ctx, userID, agent.ID, version, updatedYAML, curInst, extras); err != nil {
		return "", err
	}
	return version, nil
}

func (s *Server) renderSaveThread(w http.ResponseWriter, r *http.Request, user store.User, agent store.Agent, view saveThreadView, status int) {
	p, err := s.shell(r, user)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p.Page = "save-thread"
	p.Title = "Save thread as routine or skill"
	p.HasAgent = true
	p.Agent = s.paintAgent(r.Context(), user.ID, agent, true, userLocation(user.Timezone))
	p.SaveThread = view
	p.markOn(agent.ID)
	s.render(w, status, "app", finish(p))
}

func (s *Server) buildSaveThreadView(ctx context.Context, user store.User, agent store.Agent, threadID, mode string, sum ThreadSummary, errMsg string) saveThreadView {
	base := "/agents/" + url.PathEscape(agent.ID) + "/threads/" + url.PathEscape(threadID) + "/save"
	trigger := strings.TrimSpace(sum.TriggerKind)
	if trigger != store.TriggerSchedule && trigger != store.TriggerWebhook && trigger != store.TriggerBoth {
		trigger = store.TriggerSchedule
	}
	cronExpr := strings.TrimSpace(sum.Cron)
	if cronExpr == "" {
		cronExpr = "0 8 * * 1-5"
	}
	if _, err := cron.Parse(cronExpr); err != nil {
		cronExpr = "0 8 * * 1-5"
	}
	presets := append([]presetChoice(nil), routinePresets...)
	matched := false
	for i := range presets {
		if presets[i].Cron != "" && presets[i].Cron == cronExpr {
			presets[i].On = true
			matched = true
		}
	}
	if !matched {
		for i := range presets {
			if presets[i].ID == "custom" {
				presets[i].On = true
			}
		}
	}
	approval := strings.TrimSpace(sum.ApprovalPolicy)
	if approval != store.ApprovalDeny {
		approval = store.ApprovalWait
	}
	var saved []savedSkillItem
	if b, err := s.store.LatestBundle(ctx, user.ID, agent.ID); err == nil {
		saved = listCustomSkills(b.Extras)
	}
	return saveThreadView{
		AgentID:         agent.ID,
		AgentName:       agent.Name,
		ThreadID:        threadID,
		BackHref:        "/agents/" + url.PathEscape(agent.ID) + "?thread=" + url.QueryEscape(threadID),
		Mode:            mode,
		RoutineTabHref:  base + "?mode=routine",
		SkillTabHref:    base + "?mode=skill",
		Err:             errMsg,
		SecretsScrubbed: sum.SecretsScrubbed,
		UsedModel:       sum.UsedModel,
		RoutineAction:   "/agents/" + url.PathEscape(agent.ID) + "/routines",
		PreviewURL:      "/agents/" + url.PathEscape(agent.ID) + "/routines/preview",
		RoutineName:     sum.RoutineName,
		TriggerSchedule: trigger == store.TriggerSchedule,
		TriggerWebhook:  trigger == store.TriggerWebhook,
		TriggerBoth:     trigger == store.TriggerBoth,
		HideSchedule:    trigger == store.TriggerWebhook,
		Cron:            cronExpr,
		Zone:            user.Timezone,
		Zones:           cron.Zones(user.Timezone),
		Presets:         presets,
		Preview:         previewSchedule(cronExpr, user.Timezone, s.store.Now()),
		RoutinePrompt:   sum.RoutinePrompt,
		MissedOnce:      true,
		ApprovalWait:    approval == store.ApprovalWait,
		ApprovalDeny:    approval == store.ApprovalDeny,
		SkillAction:     "/agents/" + url.PathEscape(agent.ID) + "/threads/" + url.PathEscape(threadID) + "/save-skill",
		SkillSlug:       sum.SkillSlug,
		SkillSummary:    sum.SkillSummary,
		SkillBody:       sum.SkillBody,
		SavedSkills:     saved,
	}
}

func (s *Server) summarizeForSave(ctx context.Context, userID string, agent store.Agent, msgs []store.Message, transcript string, scrubbed bool) ThreadSummary {
	fallback := fallbackThreadSummary(agent.Name, msgs, scrubbed)
	if transcript == "" {
		return fallback
	}
	s.mu.Lock()
	custom := s.threadSum
	s.mu.Unlock()
	var got ThreadSummary
	var err error
	if custom != nil {
		got, err = custom.SummarizeThread(ctx, userID, agent.Model, agent.Name, transcript)
	} else {
		got, err = s.modelSummarizeThread(ctx, userID, agent.Model, agent.Name, transcript)
	}
	if err != nil {
		return fallback
	}
	return normalizeThreadSummary(got, fallback, scrubbed)
}

const summarizeThreadSystem = `You convert a completed agent chat thread into a reusable routine draft and a reusable SKILL.md procedure. Return JSON only with these string fields:
routine_name: short name (max 80 chars)
trigger_kind: "schedule" or "webhook"
cron: valid 5-field cron expression (e.g. "0 8 * * 1-5")
routine_prompt: clear prompt instructions the agent can run unattended
approval_policy: "wait" or "deny"
skill_slug: lowercase slug using letters, digits, and single hyphens (2 to 48 chars)
skill_summary: single-line summary (max 180 chars)
skill_body: clear markdown procedure steps for SKILL.md
Never include secrets, tokens, passwords, or private keys.`

func (s *Server) modelSummarizeThread(ctx context.Context, userID, agentModel, agentName, transcript string) (ThreadSummary, error) {
	endpoint, apiModel, key, ok := s.ownerSummarizeTarget(ctx, userID, agentModel)
	if !ok {
		return ThreadSummary{}, errors.New("no summarizer model configured")
	}
	callCtx, cancel := context.WithTimeout(ctx, saveThreadSummarizeTimeout)
	defer cancel()
	payload, err := json.Marshal(describeRequest{
		Model: apiModel,
		Messages: []describeMessage{
			{Role: "system", Content: summarizeThreadSystem},
			{Role: "user", Content: "Agent: " + agentName + "\n\nThread transcript:\n" + transcript},
		},
		ResponseFormat: describeFormat{Type: "json_object"},
	})
	if err != nil {
		return ThreadSummary{}, err
	}
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return ThreadSummary{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	client := &http.Client{
		Timeout: saveThreadSummarizeTimeout + 2*time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	res, err := client.Do(req)
	if err != nil {
		return ThreadSummary{}, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return ThreadSummary{}, errors.New("upstream error")
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return ThreadSummary{}, err
	}
	var wrap struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil || len(wrap.Choices) == 0 {
		return ThreadSummary{}, errors.New("bad response")
	}
	obj := extractJSON(stripFence(contentText(wrap.Choices[0].Message.Content)))
	if obj == "" {
		return ThreadSummary{}, errors.New("no json")
	}
	var out ThreadSummary
	if err := json.Unmarshal([]byte(obj), &out); err != nil {
		return ThreadSummary{}, err
	}
	out.UsedModel = true
	return out, nil
}

func (s *Server) ownerSummarizeTarget(ctx context.Context, userID, agentModel string) (endpoint, apiModel, key string, ok bool) {
	candidates := []string{strings.TrimSpace(agentModel), strings.TrimSpace(s.defaultConfiguredModel(ctx, userID))}
	seen := map[string]bool{}
	for _, m := range candidates {
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		ep, api, found := castcfg.ChatCompletions(m)
		if !found || ep == "" || api == "" {
			continue
		}
		slot, hasSlot := slotForModel(m)
		if !hasSlot {
			continue
		}
		_, val, _ := s.accountVault(ctx, userID, []string{slot.ID, slot.Manifest})
		val = strings.TrimSpace(val)
		if val == "" {
			val = strings.TrimSpace(providerEnv(slot.Manifest))
		}
		if val == "" {
			continue
		}
		return ep, api, val, true
	}
	return "", "", "", false
}

func normalizeThreadSummary(got, fallback ThreadSummary, scrubbed bool) ThreadSummary {
	out := fallback
	out.UsedModel = got.UsedModel
	out.SecretsScrubbed = scrubbed
	if v, s := scrubMultilineSecrets(got.RoutineName); singleLine(v) != "" {
		out.RoutineName = clipRunes(singleLine(v), 80)
		out.SecretsScrubbed = out.SecretsScrubbed || s
	}
	switch strings.ToLower(strings.TrimSpace(got.TriggerKind)) {
	case store.TriggerSchedule, store.TriggerWebhook, store.TriggerBoth:
		out.TriggerKind = strings.ToLower(strings.TrimSpace(got.TriggerKind))
	}
	if c := strings.TrimSpace(got.Cron); c != "" {
		if sched, err := cron.Parse(c); err == nil && !cron.TooFrequent(sched, time.UTC) {
			out.Cron = c
		}
	}
	if v, s := scrubMultilineSecrets(got.RoutinePrompt); strings.TrimSpace(v) != "" {
		out.RoutinePrompt = cutBytes(strings.TrimSpace(v), 8000)
		out.SecretsScrubbed = out.SecretsScrubbed || s
	}
	switch strings.ToLower(strings.TrimSpace(got.ApprovalPolicy)) {
	case store.ApprovalWait, store.ApprovalDeny:
		out.ApprovalPolicy = strings.ToLower(strings.TrimSpace(got.ApprovalPolicy))
	}
	if slug := makeSkillSlug(got.SkillSlug); slug != "" {
		out.SkillSlug = slug
	}
	if v, s := scrubMultilineSecrets(got.SkillSummary); singleLine(v) != "" {
		out.SkillSummary = clipRunes(singleLine(v), maxCustomSkillSummaryRunes)
		out.SecretsScrubbed = out.SecretsScrubbed || s
	}
	if v, s := scrubMultilineSecrets(got.SkillBody); strings.TrimSpace(v) != "" {
		out.SkillBody = cutBytes(strings.TrimSpace(v), maxCustomSkillBodyBytes)
		out.SecretsScrubbed = out.SecretsScrubbed || s
	}
	return out
}

func buildScrubbedTranscript(msgs []store.Message) (string, bool) {
	var b strings.Builder
	scrubbed := false
	for _, m := range msgs {
		if m.AuthorKind != "user" && m.AuthorKind != "agent" {
			continue
		}
		text, hit := scrubMultilineSecrets(strings.TrimSpace(m.Body))
		if hit {
			scrubbed = true
		}
		if text == "" {
			continue
		}
		role := "User"
		if m.AuthorKind == "agent" {
			role = "Agent"
		}
		entry := role + ": " + clipRunes(text, 1500) + "\n\n"
		if b.Len()+len(entry) > 12000 {
			break
		}
		b.WriteString(entry)
	}
	return strings.TrimSpace(b.String()), scrubbed
}

func fallbackThreadSummary(agentName string, msgs []store.Message, scrubbed bool) ThreadSummary {
	var firstUser, lastAgent string
	var userRequests []string
	for _, m := range msgs {
		if m.AuthorKind == "user" {
			cleaned, hit := scrubMultilineSecrets(strings.TrimSpace(m.Body))
			scrubbed = scrubbed || hit
			if cleaned != "" {
				if firstUser == "" {
					firstUser = cleaned
				}
				if len(userRequests) < 4 {
					userRequests = append(userRequests, clipRunes(singleLine(cleaned), 240))
				}
			}
		} else if m.AuthorKind == "agent" {
			cleaned, hit := scrubMultilineSecrets(strings.TrimSpace(m.Body))
			scrubbed = scrubbed || hit
			if cleaned != "" {
				lastAgent = cleaned
			}
		}
	}
	baseTitle := clipRunes(singleLine(firstUser), 60)
	if baseTitle == "" {
		baseTitle = agentName + " workflow"
	}
	var prompt strings.Builder
	prompt.WriteString("Run this workflow consistently:\n")
	for i, req := range userRequests {
		prompt.WriteString(strconv.Itoa(i+1) + ". " + req + "\n")
	}
	if lastAgent != "" {
		prompt.WriteString("\nExpected output style based on prior run:\n")
		prompt.WriteString(clipRunes(lastAgent, 900))
	}
	var skillBody strings.Builder
	skillBody.WriteString("## When to use this skill\n\n")
	skillBody.WriteString("Use this procedure when asked to repeat: " + baseTitle + ".\n\n")
	skillBody.WriteString("## Steps\n\n")
	for i, req := range userRequests {
		skillBody.WriteString(strconv.Itoa(i+1) + ". " + req + "\n")
	}
	if lastAgent != "" {
		skillBody.WriteString("\n## Reference output\n\n")
		skillBody.WriteString(clipRunes(lastAgent, 1200) + "\n")
	}
	return ThreadSummary{
		RoutineName:     clipRunes(baseTitle, 80),
		TriggerKind:     store.TriggerSchedule,
		Cron:            "0 8 * * 1-5",
		RoutinePrompt:   strings.TrimSpace(prompt.String()),
		ApprovalPolicy:  store.ApprovalWait,
		SkillSlug:       makeSkillSlug(baseTitle),
		SkillSummary:    clipRunes("Reusable procedure for: "+baseTitle, maxCustomSkillSummaryRunes),
		SkillBody:       strings.TrimSpace(skillBody.String()),
		UsedModel:       false,
		SecretsScrubbed: scrubbed,
	}
}

// scrubMultilineSecrets redacts secret-shaped tokens, Bearer credentials, and
// PEM private keys while preserving line breaks.
func scrubMultilineSecrets(in string) (string, bool) {
	if strings.TrimSpace(in) == "" {
		return in, false
	}
	changed := false
	lines := strings.Split(in, "\n")
	inPEM := false
	for i, line := range lines {
		upper := strings.ToUpper(line)
		if strings.Contains(upper, "-----BEGIN ") && strings.Contains(upper, "PRIVATE KEY-----") {
			inPEM = true
			lines[i] = "[REDACTED PRIVATE KEY]"
			changed = true
			continue
		}
		if inPEM {
			if strings.Contains(upper, "-----END ") && strings.Contains(upper, "PRIVATE KEY-----") {
				inPEM = false
			}
			lines[i] = ""
			changed = true
			continue
		}
		scrubbed, hit := scrubLineTokens(line)
		if hit {
			changed = true
			lines[i] = scrubbed
		}
	}
	if !changed {
		return in, false
	}
	return strings.Join(lines, "\n"), true
}

func scrubLineTokens(line string) (string, bool) {
	if strings.TrimSpace(line) == "" {
		return line, false
	}
	changed := false
	// Preserve leading indentation.
	trimmed := strings.TrimLeft(line, " \t")
	indent := line[:len(line)-len(trimmed)]
	words := strings.Fields(trimmed)
	for i := 0; i < len(words); i++ {
		bare, prefix, suffix := trimEdge(words[i])
		if strings.EqualFold(bare, "bearer") && i+1 < len(words) {
			nextBare, nextPre, nextSuf := trimEdge(words[i+1])
			if len(nextBare) >= 8 {
				words[i+1] = nextPre + "********" + nextSuf
				changed = true
				i++
				continue
			}
		}
		if bare != "" && secretToken(bare) {
			words[i] = prefix + "********" + suffix
			changed = true
			continue
		}
		// Scrub KEY=VALUE pairs when VALUE looks like a secret token.
		if eq := strings.IndexByte(bare, '='); eq > 0 && eq < len(bare)-1 {
			val := bare[eq+1:]
			valBare, _, _ := trimEdge(val)
			if secretToken(valBare) {
				words[i] = prefix + bare[:eq+1] + "********" + suffix
				changed = true
			}
		}
	}
	if !changed {
		return line, false
	}
	return indent + strings.Join(words, " "), true
}

func makeSkillSlug(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	prevDash := true
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 44 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if len(slug) < 2 {
		slug = "saved-workflow"
	}
	if !bundle.ValidCustomSkillSlug(slug) {
		slug = "custom-" + slug
		if len(slug) > 48 {
			slug = strings.TrimRight(slug[:48], "-")
		}
	}
	if !bundle.ValidCustomSkillSlug(slug) {
		return "saved-workflow"
	}
	return slug
}

func singleLine(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !space {
				b.WriteByte(' ')
				space = true
			}
			continue
		}
		b.WriteRune(r)
		space = false
	}
	return strings.TrimSpace(b.String())
}

func formatSkillMarkdown(slug, summary, body string) string {
	// Quote YAML description safely using JSON string encoding (valid YAML scalar).
	quotedSummary, _ := json.Marshal(singleLine(summary))
	return "---\nname: " + slug + "\ndescription: " + string(quotedSummary) + "\n---\n\n" + strings.TrimSpace(body) + "\n"
}

func listCustomSkills(extras map[string]string) []savedSkillItem {
	var out []savedSkillItem
	for path, body := range extras {
		slug, ok := bundle.IsCustomSkillFile(path)
		if !ok {
			continue
		}
		out = append(out, savedSkillItem{
			Slug:    slug,
			Path:    path,
			Summary: extractSkillSummary(body),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out
}

func extractSkillSummary(md string) string {
	lines := strings.Split(md, "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return ""
	}
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) == "---" {
			break
		}
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "description:"); ok {
			rest = strings.TrimSpace(rest)
			var unquoted string
			if json.Unmarshal([]byte(rest), &unquoted) == nil {
				return unquoted
			}
			return strings.Trim(rest, `"'`)
		}
	}
	return ""
}

// registerCustomSkillYAML ensures skills/<slug> is present in agent.yaml's
// skills list without disturbing built-in skills or other fields.
func registerCustomSkillYAML(src, slug, summary string) string {
	if strings.TrimSpace(src) == "" || !bundle.ValidCustomSkillSlug(slug) {
		return src
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
		return src
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return src
	}
	root := doc.Content[0]
	var skills *yaml.Node
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "skills" {
			skills = root.Content[i+1]
			break
		}
	}
	if skills == nil {
		skills = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		root.Content = append(root.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "skills"},
			skills,
		)
	}
	if skills.Kind != yaml.SequenceNode {
		return src
	}
	entry := &yaml.Node{
		Kind: yaml.MappingNode,
		Tag:  "!!map",
		Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "name"},
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: slug},
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "description"},
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: singleLine(summary)},
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "path"},
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "skills/" + slug},
		},
	}
	replaced := false
	for i, item := range skills.Content {
		if item.Kind == yaml.MappingNode {
			for j := 0; j+1 < len(item.Content); j += 2 {
				if item.Content[j].Value == "name" && strings.TrimSpace(item.Content[j+1].Value) == slug {
					skills.Content[i] = entry
					replaced = true
					break
				}
			}
		} else if item.Kind == yaml.ScalarNode && strings.TrimSpace(item.Value) == slug {
			skills.Content[i] = entry
			replaced = true
		}
		if replaced {
			break
		}
	}
	if !replaced {
		skills.Content = append(skills.Content, entry)
	}
	raw, err := yaml.Marshal(&doc)
	if err != nil || strings.TrimSpace(string(raw)) == "" {
		return src
	}
	return string(raw)
}

func registerAllCustomSkillsYAML(src string, extras map[string]string) string {
	for _, item := range listCustomSkills(extras) {
		summary := item.Summary
		if summary == "" {
			summary = "Reusable skill " + item.Slug
		}
		src = registerCustomSkillYAML(src, item.Slug, summary)
	}
	return src
}
