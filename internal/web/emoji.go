package web

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/scott/castbot/internal/chattool"
	"github.com/scott/castbot/internal/run"
	"github.com/scott/castbot/internal/store"
)

const (
	chatReactBad  = "Choose one of 👍, 👎, ❤️, 🎉, 👀, or 🤔."
	chatReactNone = "No message to react to."
)

type reactionView struct {
	Emoji  string
	Label  string
	Name   string
	Letter string
	Color  string
}

type emojiPickerView struct {
	URL       string
	Target    string
	Swap      string
	CSRF      string
	MessageID string
	ThreadID  string
	Choices   []chattool.EmojiChoice
}

type reactSlotView struct {
	ID        string
	Reactions []reactionView
	OOB       bool
}

func (s *Server) postEmojiReply(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		s.postSharedEmojiReply(w, r, user)
		return
	}
	if s.missing(w, err) {
		return
	}
	if s.refuseReplacing(w, r, user.ID, agent.ID) {
		return
	}
	emoji, valid := chattool.NormalizeEmoji(r.FormValue("emoji"))
	if !valid {
		http.Error(w, "Invalid emoji.\n", http.StatusBadRequest)
		return
	}
	thread, err := s.pickThread(r, user.ID, agent.ID)
	if s.missing(w, err) {
		return
	}
	if thread.Kind == "agent_dm" || thread.Kind == "agent_chat" {
		http.Error(w, "Not found\n", http.StatusNotFound)
		return
	}
	target, err := s.emojiReplyTarget(r.Context(), user.ID, thread.ID, r.FormValue("reply_to"))
	if s.missing(w, err) {
		return
	}
	author := user.ID
	if su := from(r).User; su != nil && su.ID != "" {
		author = su.ID
	}
	if s.holdingForGreet(r.Context(), user.ID, agent.ID) {
		msg, err := s.store.CreateOriginMessage(r.Context(), user.ID, thread.ID, "user", author, emoji, "waiting")
		if s.bad(w, err) {
			return
		}
		if err := s.store.TouchAgentUse(r.Context(), user.ID, agent.ID); err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		if r.Header.Get("HX-Request") == "true" {
			av := presentAgent(agent, true, userLocation(user.Timezone))
			msgs := presentMessages([]store.Message{msg}, av, s.store.Now(), userLocation(user.Timezone))
			for i := range msgs {
				msgs[i].ShowDay = false
				msgs[i].Wait = "Waiting · sends when " + agent.Name + " is up"
			}
			s.render(w, http.StatusOK, "turn", page{CSRF: from(r).CSRF, Messages: msgs})
			return
		}
		http.Redirect(w, r, "/agents/"+url.PathEscape(agent.ID), http.StatusSeeOther)
		return
	}
	msg, err := s.store.CreateMessage(r.Context(), user.ID, thread.ID, "user", author, emoji)
	if s.bad(w, err) {
		return
	}
	if err := s.store.TouchAgentUse(r.Context(), user.ID, agent.ID); err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	promptText := s.emojiPromptText(r.Context(), user.ID, thread.ID, target, msg.ID, emoji)
	var runRow store.Run
	s.withAgent(agent.ID, func() {
		busy, _ := s.store.AgentBusy(r.Context(), user.ID, agent.ID)
		created, cerr := s.store.CreateRun(r.Context(), user.ID, thread.ID, agent.ID)
		if cerr != nil {
			return
		}
		if cerr = s.store.SetMessageRun(r.Context(), user.ID, msg.ID, created.ID); cerr != nil {
			return
		}
		runRow = created
		if busy {
			return
		}
		s.runs.Start(runJob(user.ID, thread.ID, agent.ID, runRow.ID, msg.ID, promptText, thread.CastSessionID, s.priorTurns(r.Context(), user.ID, thread.ID, msg.ID)))
	})
	if runRow.ID == "" {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		av := presentAgent(agent, true, userLocation(user.Timezone))
		loc := userLocation(user.Timezone)
		live := s.paintLive(r.Context(), user, runRow, av, from(r).CSRF)
		live.Side = template.HTML(s.sideOOB(r.Context(), user, agent.ID))
		p := page{
			CSRF:     from(r).CSRF,
			Messages: presentMessages([]store.Message{msg}, av, s.store.Now(), loc),
			Lives:    []liveView{live},
		}
		for i := range p.Messages {
			p.Messages[i].ShowDay = false
		}
		s.render(w, http.StatusOK, "turn", p)
		return
	}
	targetURL := "/agents/" + url.PathEscape(agent.ID)
	if thread.Kind != "dm" {
		targetURL += "?thread=" + url.QueryEscape(thread.ID)
	}
	http.Redirect(w, r, targetURL, http.StatusSeeOther)
}

func (s *Server) postSharedEmojiReply(w http.ResponseWriter, r *http.Request, user store.User) {
	owner, agent, err := s.store.TeamAccess(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	if s.refuseReplacing(w, r, owner.ID, agent.ID) {
		return
	}
	emoji, valid := chattool.NormalizeEmoji(r.FormValue("emoji"))
	if !valid {
		http.Error(w, "Invalid emoji.\n", http.StatusBadRequest)
		return
	}
	dm, err := s.store.TeamDM(r.Context(), user.ID, agent.ID)
	if s.missing(w, err) {
		return
	}
	if thread := strings.TrimSpace(r.FormValue("thread")); thread != "" && thread != dm.ID {
		s.missing(w, store.ErrNotFound)
		return
	}
	target, err := s.emojiReplyTarget(r.Context(), owner.ID, dm.ID, r.FormValue("reply_to"))
	if s.missing(w, err) {
		return
	}
	msg, err := s.store.CreateSharedMessage(r.Context(), user.ID, agent.ID, emoji)
	if s.bad(w, err) {
		return
	}
	if err := s.store.TouchSharedUse(r.Context(), user.ID, agent.ID); err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	promptText := s.emojiPromptText(r.Context(), owner.ID, dm.ID, target, msg.ID, emoji)
	var runRow store.Run
	s.withAgent(agent.ID, func() {
		busy, _ := s.store.AgentBusy(r.Context(), owner.ID, agent.ID)
		created, cerr := s.store.CreateRun(r.Context(), owner.ID, dm.ID, agent.ID)
		if cerr != nil {
			return
		}
		if cerr = s.store.SetMessageRun(r.Context(), owner.ID, msg.ID, created.ID); cerr != nil {
			return
		}
		runRow = created
		if busy {
			return
		}
		s.runs.Start(runJob(owner.ID, dm.ID, agent.ID, runRow.ID, msg.ID, promptText, dm.CastSessionID, s.priorTurns(r.Context(), owner.ID, dm.ID, msg.ID)))
	})
	if runRow.ID == "" {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		av := presentAgent(agent, true, userLocation(user.Timezone))
		loc := userLocation(user.Timezone)
		live := stripLive(s.paintLive(r.Context(), owner, runRow, av, from(r).CSRF))
		live.Side = template.HTML(s.sideOOB(r.Context(), user, agent.ID))
		views := presentMessages([]store.Message{msg}, av, s.store.Now(), loc)
		for i := range views {
			views[i].ShowDay = false
		}
		if authors, err := s.store.DistinctThreadUserAuthors(r.Context(), owner.ID, dm.ID); err == nil && len(authors) > 1 {
			users, _ := s.store.GetUsersByIDs(r.Context(), authors)
			if u, ok := users[msg.AuthorID]; ok && strings.TrimSpace(u.DisplayName) != "" {
				views[0].Name = strings.TrimSpace(u.DisplayName)
			} else {
				views[0].Name = "Former member"
			}
		}
		s.render(w, http.StatusOK, "turn", page{
			CSRF:     from(r).CSRF,
			Messages: views,
			Lives:    []liveView{live},
		})
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(agent.ID), http.StatusSeeOther)
}

func (s *Server) groupEmojiReply(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	threadID := r.PathValue("id")
	th, err := s.store.GroupAccess(r.Context(), user.ID, threadID)
	if s.missing(w, err) {
		return
	}
	emoji, valid := chattool.NormalizeEmoji(r.FormValue("emoji"))
	if !valid {
		http.Error(w, "Invalid emoji.\n", http.StatusBadRequest)
		return
	}
	target, err := s.emojiReplyTarget(r.Context(), th.UserID, th.ID, r.FormValue("reply_to"))
	if s.missing(w, err) {
		return
	}
	agents, err := s.store.GroupAgents(r.Context(), user.ID, threadID)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	body := emoji
	for _, ag := range agents {
		if ag.ID == target.AuthorID && strings.TrimSpace(ag.Name) != "" {
			body = "@" + strings.TrimSpace(ag.Name) + " " + emoji
			break
		}
	}
	msg, err := s.store.CreateGroupMessage(r.Context(), user.ID, threadID, body)
	if s.missing(w, err) {
		return
	}
	s.startGroupReplies(r.Context(), th, msg, agents)
	if r.Header.Get("HX-Request") == "true" {
		p, err := s.groupPage(r, user, threadID)
		if err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		s.render(w, http.StatusOK, "groupFeed", p)
		return
	}
	http.Redirect(w, r, "/groups/"+url.PathEscape(threadID), http.StatusSeeOther)
}

// emojiReplyTarget verifies that replyTo names an agent-authored message in threadID.
func (s *Server) emojiReplyTarget(ctx context.Context, ownerID, threadID, replyTo string) (store.Message, error) {
	id := strings.TrimSpace(replyTo)
	if id == "" {
		return store.Message{}, store.ErrNotFound
	}
	msg, err := s.store.GetMessage(ctx, ownerID, id)
	if err != nil {
		return store.Message{}, err
	}
	if msg.ThreadID != threadID || msg.AuthorKind != "agent" {
		return store.Message{}, store.ErrNotFound
	}
	return msg, nil
}

// emojiPromptText returns emoji directly when replying to the latest visible
// message before newMsgID, or includes a brief excerpt when replying to an
// earlier bot message so the agent knows what the operator reacted to.
func (s *Server) emojiPromptText(ctx context.Context, ownerID, threadID string, target store.Message, newMsgID, emoji string) string {
	msgs, err := s.store.ListMessages(ctx, ownerID, threadID)
	if err != nil {
		return emoji
	}
	var lastVisibleID string
	for _, m := range msgs {
		if m.ID == newMsgID {
			break
		}
		if m.Origin == "mention" || m.Origin == "look" || m.Origin == "pass" || m.Origin == "setup" || m.Origin == "relay" || m.Origin == "reaction" {
			continue
		}
		if m.AuthorKind == "agent" || m.AuthorKind == "user" {
			lastVisibleID = m.ID
		}
	}
	if lastVisibleID == "" || lastVisibleID == target.ID {
		return emoji
	}
	excerpt := strings.Join(strings.Fields(strings.TrimSpace(target.Body)), " ")
	if excerpt == "" {
		return emoji
	}
	return emoji + "\n\n(Emoji reply to your earlier message: \"" + clipRunes(excerpt, 160) + "\")"
}

// reactMessageNow attaches an emoji reaction from caller onto the triggering
// operator message of the active run (or the specified runID/messageID from a
// fallback fence).
func (s *Server) reactMessageNow(ctx context.Context, user store.User, caller store.Agent, emojiRaw, runID, messageID string) (string, bool, string) {
	emoji, ok := chattool.NormalizeEmoji(emojiRaw)
	if !ok {
		return chatReactBad, true, ""
	}
	rid := strings.TrimSpace(runID)
	if rid == "" {
		rows, err := s.store.ListOpenRuns(ctx, user.ID)
		if err != nil {
			return chatReactNone, true, ""
		}
		for _, row := range rows {
			if row.AgentID != caller.ID {
				continue
			}
			if row.Status != "streaming" && row.Status != "waiting_approval" {
				continue
			}
			if rid != "" {
				return chatReactNone, true, ""
			}
			rid = row.ID
		}
		if rid == "" {
			return chatReactNone, true, ""
		}
	}
	if !s.runAllowsWorkspaceRead(ctx, user.ID, rid, messageID) {
		return "That request was rejected.", true, ""
	}
	target, err := s.reactionTargetForRun(ctx, user.ID, rid, messageID)
	if err != nil {
		return chatReactNone, true, ""
	}
	if _, err := s.store.AddReaction(ctx, user.ID, target.ThreadID, target.ID, "agent", caller.ID, emoji); err != nil {
		return "Reaction could not be saved.", true, ""
	}
	return "Reacted with " + emoji + ".", false, emoji
}

// reactionTargetForRun finds the visible operator message that triggered runID.
func (s *Server) reactionTargetForRun(ctx context.Context, userID, runID, messageID string) (store.Message, error) {
	var prompt store.Message
	var err error
	if id := strings.TrimSpace(messageID); id != "" {
		prompt, err = s.store.GetMessage(ctx, userID, id)
	}
	if err != nil || prompt.ID == "" {
		prompt, err = s.store.UserMessageForRun(ctx, userID, runID)
	}
	if err != nil || prompt.ID == "" {
		return store.Message{}, store.ErrNotFound
	}
	if prompt.AuthorKind != "user" {
		return store.Message{}, store.ErrNotFound
	}
	if prompt.Origin == "mention" || prompt.Origin == "look" {
		if visible, verr := s.store.GroupTurnBefore(ctx, userID, prompt.ThreadID, prompt); verr == nil {
			return visible, nil
		}
	}
	return prompt, nil
}

// settleReactionReply collapses a redundant single-emoji bot reply into a
// hidden origin='reaction' message when the agent already attached that same
// emoji reaction to the triggering operator message during this run.
func (s *Server) settleReactionReply(job run.Job) {
	if job.UserID == "" || job.RunID == "" || job.AgentID == "" {
		return
	}
	ctx := context.Background()
	reply, err := s.store.LatestAgentReply(ctx, job.UserID, job.RunID)
	if err != nil || reply.Origin == "reaction" {
		return
	}
	if !chattool.IsSingleEmoji(reply.Body) {
		return
	}
	emoji, ok := chattool.NormalizeEmoji(reply.Body)
	if !ok {
		return
	}
	target, err := s.reactionTargetForRun(ctx, job.UserID, job.RunID, job.MessageID)
	if err != nil {
		return
	}
	reacts, err := s.store.ListMessageReactions(ctx, job.UserID, target.ID)
	if err != nil {
		return
	}
	for _, r := range reacts {
		if r.AuthorKind == "agent" && r.AuthorID == job.AgentID && r.Emoji == emoji {
			_ = s.store.MarkMessageOrigin(ctx, job.UserID, reply.ID, "reaction")
			return
		}
	}
}

func (s *Server) attachReactions(ctx context.Context, ownerID, threadID string, agents []store.Agent, views []msgView) {
	if ownerID == "" || threadID == "" || len(views) == 0 {
		return
	}
	rows, err := s.store.ListThreadReactions(ctx, ownerID, threadID)
	if err != nil || len(rows) == 0 {
		return
	}
	byAgent := make(map[string]store.Agent, len(agents))
	for _, ag := range agents {
		byAgent[ag.ID] = ag
	}
	byMsg := make(map[string][]reactionView)
	for _, row := range rows {
		byMsg[row.MessageID] = append(byMsg[row.MessageID], presentReaction(row, byAgent))
	}
	for i := range views {
		if list := byMsg[views[i].ID]; len(list) > 0 {
			views[i].Reactions = list
		}
	}
}

func presentReaction(row store.MessageReaction, byAgent map[string]store.Agent) reactionView {
	name := "Agent"
	color := "c0"
	if row.AuthorKind == "agent" {
		if ag, ok := byAgent[row.AuthorID]; ok {
			if strings.TrimSpace(ag.Name) != "" {
				name = strings.TrimSpace(ag.Name)
			}
			if ag.Color != "" {
				color = ag.Color
			}
		}
	}
	label := chattool.EmojiLabel(row.Emoji)
	if label == "" {
		label = row.Emoji
	}
	return reactionView{
		Emoji:  row.Emoji,
		Label:  name + " reacted with " + label,
		Name:   name,
		Letter: letter(name),
		Color:  color,
	}
}

func attachEmojiPickers(views []msgView, replyURL, target, swap, csrf, threadID string) {
	if replyURL == "" || csrf == "" {
		return
	}
	choices := chattool.EmojiChoices()
	for i := range views {
		v := &views[i]
		if v.Author != "agent" || v.Hide || v.Sys || v.HasCard || v.HasCardGroup || v.Desktop || v.Stamp == "" || v.ID == "" || v.ID == "stop-reply" {
			continue
		}
		v.EmojiPicker = &emojiPickerView{
			URL:       replyURL,
			Target:    target,
			Swap:      swap,
			CSRF:      csrf,
			MessageID: v.ID,
			ThreadID:  threadID,
			Choices:   choices,
		}
	}
}

func (s *Server) reactionOOBFrame(ctx context.Context, ownerID string, runRow store.Run, agent store.Agent) string {
	target, err := s.reactionTargetForRun(ctx, ownerID, runRow.ID, "")
	if err != nil {
		return ""
	}
	rows, err := s.store.ListMessageReactions(ctx, ownerID, target.ID)
	if err != nil || len(rows) == 0 {
		return ""
	}
	byAgent := map[string]store.Agent{agent.ID: agent}
	reacts := make([]reactionView, 0, len(rows))
	for _, row := range rows {
		reacts = append(reacts, presentReaction(row, byAgent))
	}
	html, err := execTemplate("msgReacts", reactSlotView{ID: target.ID, Reactions: reacts, OOB: true})
	if err != nil {
		return ""
	}
	return html
}

func (s *Server) feedReactionOOB(ctx context.Context, ownerID string, agent store.Agent, msgs []store.Message) string {
	seen := map[string]bool{}
	byAgent := map[string]store.Agent{agent.ID: agent}
	var b strings.Builder
	for _, m := range msgs {
		if m.Origin != "reaction" {
			continue
		}
		// Find any reactions in this thread from this agent and emit OOB for their targets.
		rows, err := s.store.ListThreadReactions(ctx, ownerID, m.ThreadID)
		if err != nil {
			continue
		}
		byMsg := map[string][]reactionView{}
		for _, row := range rows {
			byMsg[row.MessageID] = append(byMsg[row.MessageID], presentReaction(row, byAgent))
		}
		for msgID, reacts := range byMsg {
			if seen[msgID] {
				continue
			}
			seen[msgID] = true
			if frag, err := execTemplate("msgReacts", reactSlotView{ID: msgID, Reactions: reacts, OOB: true}); err == nil {
				b.WriteString(frag)
			}
		}
	}
	return b.String()
}
