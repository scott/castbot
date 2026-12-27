package web

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/scott/castbot/internal/auth"
	"github.com/scott/castbot/internal/store"
	"github.com/scott/castbot/internal/turn"
)

// rosterNote lists the other agents a delegating agent can ask.
func rosterNote(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return "Can ask " + names[0] + "."
	case 2:
		return "Can ask " + names[0] + " and " + names[1] + "."
	default:
		return "Can ask " + strings.Join(names[:len(names)-1], ", ") + ", and " + names[len(names)-1] + "."
	}
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	// The phone list and a sidebar search stay on this shell.
	// Opening either one does not count as using a chat.
	if r.URL.Query().Get("list") == "1" || strings.TrimSpace(r.URL.Query().Get("q")) != "" {
		s.renderAgentList(w, r, user)
		return
	}
	id, err := s.homeAgentID(r.Context(), user.ID)
	if errors.Is(err, store.ErrNotFound) {
		s.renderAgentList(w, r, user)
		return
	}
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	dest := "/agents/" + url.PathEscape(id)
	if n := r.URL.Query().Get("notice"); n != "" {
		dest += "?notice=" + url.QueryEscape(n)
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

// renderAgentList is the phone agent list and the sidebar search page.
// It is the sidebar, with no pick heading.
// Opening it does not count as using a chat, so Back does not bounce into that chat.
func (s *Server) renderAgentList(w http.ResponseWriter, r *http.Request, user store.User) {
	p, err := s.shell(r, user)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p.Page = "home"
	p.Title = "Agents"
	if n, ok := notices[r.URL.Query().Get("notice")]; ok {
		p.Notice = n
	}
	s.render(w, http.StatusOK, "app", finish(p))
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !panelPartial(r) {
		if err := s.store.TouchAgentUse(r.Context(), user.ID, id); err != nil && !errors.Is(err, store.ErrNotFound) {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
	}
	if _, err := s.store.GetAgent(r.Context(), user.ID, id); errors.Is(err, store.ErrNotFound) {
		if requestedPanel(r) == "computer" {
			s.missing(w, err)
			return
		}
		s.paintSharedChat(w, r, user)
		return
	} else if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	formError := ""
	if r.URL.Query().Get("notice") == "running" {
		formError = stillRunning
	}
	s.renderChat(w, r, user, id, r.URL.Query().Get("pane") == "1", "chat", http.StatusOK, formError)
}

func (s *Server) renderChat(w http.ResponseWriter, r *http.Request, user store.User, id string, pane bool, tab string, status int, formError string) {
	s.renderAgent(w, r, user, id, pane, tab, status, formError)
}

func (s *Server) renderAgent(w http.ResponseWriter, r *http.Request, user store.User, id string, pane bool, tab string, status int, formError string) error {
	agent, err := s.store.GetAgent(r.Context(), user.ID, id)
	if s.missing(w, err) {
		return nil
	}
	s.maybeGreet(r.Context(), user.ID, agent.ID)
	if fresh, ferr := s.store.GetAgent(r.Context(), user.ID, id); ferr == nil {
		agent = fresh
	}
	machine := s.syncMachine(r.Context(), user.ID, &agent)
	loc := userLocation(user.Timezone)
	if machine.LastWake != "" {
		if t, ok := inZone(machine.LastWake, loc); ok {
			machine.LastWake = t.Format("Jan 2, 3:04 PM")
		}
	}
	if machine.ShowFirst {
		if machine.FirstRunning == "" {
			machine.FirstRunning = "unknown"
		} else if t, ok := inZone(machine.FirstRunning, loc); ok {
			machine.FirstRunning = t.Format("Jan 2, 3:04 PM")
		}
	}
	isMachineCard := strings.HasSuffix(r.URL.Path, "/machine/card") || strings.HasSuffix(r.URL.Path, "/machine/refresh")
	isPanelOnly := panelPartial(r)
	isSwitch := switchPartial(r)
	needShell := !isMachineCard && !isPanelOnly && !isSwitch
	panelAsk := requestedPanel(r)
	if wantsConfirm(r) || wantsRollback(r) || resizeTarget(r) != "" {
		panelAsk = "machine"
	}

	var p page
	if needShell {
		p, err = s.shell(r, user)
		if err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return nil
		}
	} else {
		p = page{
			Theme:    user.Theme,
			CSRF:     from(r).CSRF,
			User:     user,
			HasUser:  true,
			Initials: initials(user.DisplayName),
		}
		if isPanelOnly && panelAsk == "approvals" {
			if n, cerr := s.store.PendingApprovalCount(r.Context(), user.ID); cerr == nil {
				p.Approvals = n
			}
		}
	}
	p.Agent = s.paintAgent(r.Context(), user.ID, agent, true, loc)
	if !isPanelOnly && !isMachineCard {
		if rows, err := s.store.ListOpenRuns(r.Context(), user.ID); err == nil {
			for _, row := range rows {
				if row.AgentID == agent.ID {
					s.decorateAgent(r.Context(), user.ID, &p.Agent, row, true)
				}
			}
		}
	}
	p.HasAgent = true
	p.Machine = machine
	if !isPanelOnly && !isMachineCard && s.canTranscribe(r.Context(), user.ID) {
		p.VoiceTranscribeURL = "/agents/" + url.PathEscape(agent.ID) + "/transcribe"
	}
	if agent.CanDelegate && !isPanelOnly && !isMachineCard {
		var names []string
		if needShell {
			for _, sec := range p.Sections {
				for _, ag := range sec.Agents {
					if ag.ID == agent.ID || strings.TrimSpace(ag.Name) == "" {
						continue
					}
					names = append(names, ag.Name)
				}
			}
		} else if list, lerr := s.store.ListAgents(r.Context(), user.ID); lerr == nil {
			for _, ag := range list {
				if ag.ID == agent.ID || strings.TrimSpace(ag.Name) == "" {
					continue
				}
				names = append(names, ag.Name)
			}
		}
		p.RosterNote = rosterNote(names)
	}
	p.FormError = formError
	if n, ok := notices[r.URL.Query().Get("notice")]; ok {
		p.Notice = n
	}
	p.Pane = pane
	if needShell {
		p.markOn(agent.ID)
	}
	var current store.Thread
	if !isMachineCard && (!isPanelOnly || panelAsk == "routines") {
		threads, err := s.store.ListThreadsByAgent(r.Context(), user.ID, agent.ID)
		if err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return nil
		}
		current, err = s.pickThread(r, user.ID, agent.ID)
		if err != nil && len(threads) > 0 {
			http.Error(w, "Not found\n", http.StatusNotFound)
			return nil
		}
		if !isPanelOnly {
			showThreads := false
			for _, t := range threads {
				if t.Kind == "cli" || t.Kind == "agent_dm" || t.Kind == "agent_chat" {
					showThreads = true
					break
				}
			}
			if showThreads {
				for _, t := range threads {
					title := t.Title
					if title == "" || (t.Kind != "cli" && t.Kind != "agent_dm" && t.Kind != "agent_chat") {
						title = "Chat"
					}
					p.Threads = append(p.Threads, threadView{
						Title: title,
						Href:  "/agents/" + url.PathEscape(agent.ID) + "?thread=" + url.QueryEscape(t.ID),
						On:    t.ID == current.ID,
					})
				}
			}
		}
	}
	if !isMachineCard && !isPanelOnly && current.ID != "" {
		p.ThreadID = current.ID
		msgs, err := s.store.ListMessages(r.Context(), user.ID, current.ID)
		if err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return nil
		}
		p.Messages = presentMessages(msgs, p.Agent, s.store.Now(), loc)
		if current.Kind == "dm" {
			s.nameHumanLines(r.Context(), current.Kind, msgs, p.Messages)
		}
		if current.Kind == "agent_dm" || current.Kind == "agent_chat" {
			s.labelSpeakers(r.Context(), user.ID, msgs, p.Messages)
		}
		s.linkMentionedFiles(r.Context(), user.ID, agent.ID, p.Messages)
		p.Lives = s.loadLives(r, user, current.ID, p.Agent)
		p.CanSaveThread = canSaveThread(user.ID, current, msgs, p.Lives)
		if rows, err := s.store.ListThreadApprovals(r.Context(), user.ID, current.ID); err == nil {
			live := map[string]bool{}
			for _, lv := range p.Lives {
				if !lv.Failed {
					live[lv.RunID] = true
				}
			}
			pres := s.newApprovalPresenter(r.Context(), user, from(r).CSRF)
			var cards []cardView
			for _, row := range rows {
				cards = append(cards, pres.present(row))
			}
			p.Messages = groupFoldedApprovals(weaveCards(p.Messages, cards, live))
		}
		if len(p.Lives) == 0 {
			secrets := s.secretCardViews(r.Context(), user, agent.ID, from(r).CSRF)
			connects := s.connectCardViews(r.Context(), user, agent.ID, from(r).CSRF)
			deletes := s.secretDeleteViews(r.Context(), user, agent.ID, from(r).CSRF)
			p.Messages = groupFoldedApprovals(weaveCards(p.Messages, append(append(connects, deletes...), secrets...), map[string]bool{}))
		}
		// The run stream does not append another person's line. The poll does,
		// and only while someone else can post in this primary chat.
		if current.Kind == "dm" {
			if shares, serr := s.store.ListShares(r.Context(), user.ID, agent.ID); serr == nil && len(shares) > 0 {
				since := ""
				if len(msgs) > 0 {
					since = msgs[len(msgs)-1].ID
				}
				var pollRun string
				for _, lv := range p.Lives {
					if !lv.Failed {
						pollRun = lv.RunID
					}
				}
				p.Poll = feedPath(agent.ID, since, pollRun)
			}
		}
	}
	if tab == "machine" || panelAsk == "machine" || isMachineCard || (!isPanelOnly && tab == "") {
		tokens, err := s.store.ListCLITokens(r.Context(), user.ID, agent.ID)
		if err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return nil
		}
		for _, tok := range tokens {
			p.CLITokens = append(p.CLITokens, cliTokenView(tok, loc))
		}
		if slug, err := s.store.CLISlug(r.Context(), user.ID, agent.ID); err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return nil
		} else {
			p.CLIName = slug
		}
	}
	if flash, ok := r.Context().Value(flashKey{}).(cliFlash); ok {
		p.CLIBlob = flash.blob
		p.CLINote = flash.note
	}
	if !isMachineCard && (!isPanelOnly || panelAsk == "routines") {
		s.attachRoutines(r, user, agent, current, &p)
	}
	if filter := strings.TrimSpace(r.URL.Query().Get("threads")); filter != "" {
		if err := s.filterRoutineThreads(r, user, agent, filter, &p); s.missing(w, err) {
			return nil
		}
	}
	switch tab {
	case "home":
		p.Page = "home"
		p.Tab = "chat"
	case "chat":
		p.Page = "chat"
		p.Tab = "chat"
	default:
		p.Page = tab
		p.Tab = tab
		p.StubTitle, p.StubBody = s.tabCopy(tab)
	}
	p.Title = agent.Name
	p.StartMachine = machine.CanStart && !machine.CanRetry
	if r.URL.Query().Get("panel") == "secrets" {
		p.Vault.Panel = true
		p.Pane = true
		if err := s.fillAgentSecrets(r, user, agent, &p); err != nil {
			if s.missing(w, err) {
				return nil
			}
			http.Error(w, "Error", http.StatusInternalServerError)
			return nil
		}
	}
	if isMachineCard || tab == "machine" || panelAsk == "machine" || panelAsk == "agent" || !isPanelOnly {
		s.attachReplace(r.Context(), user, agent, machine, &p)
	}
	if wantsConfirm(r) && p.Replace.CanReplace {
		p.Replace.Confirm = true
		if vm, err := s.store.LiveVM(r.Context(), user.ID, agent.ID); err == nil && vm.State == "paused" {
			p.Replace.PausedNote = true
		}
	}
	if wantsRollback(r) && p.Replace.CanRollback {
		p.Replace.RollbackConfirm = true
		if vm, err := s.store.LiveVM(r.Context(), user.ID, agent.ID); err == nil && vm.State == "paused" {
			p.Replace.PausedNote = true
		}
	}
	if !isPanelOnly || panelAsk == "files" {
		p.LowSpace = s.diskLow()
	}
	filesOn := (r.URL.Query().Get("panel") == "files" || strings.HasSuffix(r.URL.Path, "/files")) && p.Page != "machine"
	if filesOn {
		p.Page = "chat"
		p.Tab = "chat"
		p.Pane = true
		p.Panel = "files"
		p.Files = s.loadFiles(r, user, agent)
	}
	if !s.applyPanel(w, r, user, agent, &p) {
		return nil
	}
	if machinePanelShown(r, p) {
		s.fillMachineExtras(r, user, agent, &p.Machine)
	}
	if p.Page == "chat" && !isPanelOnly && !isMachineCard {
		s.attachBoot(r, user, agent, &p)
	}
	viewerID := user.ID
	if su := from(r).User; su != nil && su.ID != "" {
		viewerID = su.ID
	}
	if len(p.Messages) > 0 {
		s.fillPageCards(r.Context(), viewerID, user.WorkspaceID, p.Messages)
		if current.ID != "" {
			s.attachReactions(r.Context(), user.ID, current.ID, []store.Agent{agent}, p.Messages)
			if !p.Replace.Lock && current.Kind != "agent_dm" && current.Kind != "agent_chat" {
				attachEmojiPickers(p.Messages, "/agents/"+url.PathEscape(agent.ID)+"/emoji-reply", "#msgs", "beforeend", from(r).CSRF, current.ID)
			}
		}
	}
	if !isPanelOnly && !isMachineCard {
		s.armChatResume(&p, agent.ID, machine)
	}
	if su := from(r).User; su != nil && su.ID != "" && su.ID != user.ID {
		p.StewardOf = strings.TrimSpace(user.DisplayName)
		if p.StewardOf == "" {
			p.StewardOf = "A member"
		}
	}
	if status == 0 {
		status = http.StatusOK
	}
	name := "app"
	switch {
	case strings.HasSuffix(r.URL.Path, "/machine/card") || strings.HasSuffix(r.URL.Path, "/machine/refresh"):
		name = "machinePanel"
	case panelPartial(r), switchPartial(r):
		if outsidePanelChrome(p) {
			w.Header().Set("HX-Redirect", panelRedirect(r))
			w.WriteHeader(http.StatusNoContent)
			return nil
		}
		if switchPartial(r) {
			name = "stage"
		} else {
			name = panelTemplate(p)
		}
	default:
		if p.HasAgent {
			s.fillToasts(w, r, agent.ID, &p)
		}
	}
	return s.render(w, status, name, finish(p))
}

func (s *Server) tabCopy(tab string) (string, string) {
	switch tab {
	case "agent-routines":
		return "Routines", "Open the Routines tab in the agent panel. Each run wakes the machine and gets its own thread."
	case "agent-files":
		return "Files", "Files arrive in a later update."
	default:
		return "Machine", s.machineStateCopy()
	}
}

func (s *Server) postMessage(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		s.postSharedMessage(w, r, user)
		return
	}
	if s.missing(w, err) {
		return
	}
	if s.refuseReplacing(w, r, user.ID, agent.ID) {
		return
	}
	body := strings.TrimSpace(r.FormValue("body"))
	author := user.ID
	if su := from(r).User; su != nil && su.ID != "" {
		author = su.ID
	}
	extra, announced := s.pendingPathText(r, user.ID, agent.ID, agent.Name)
	if extra != "" {
		if body != "" {
			body += "\n\n" + extra
		} else {
			body = extra
		}
	}
	thread, err := s.pickThread(r, user.ID, agent.ID)
	if s.missing(w, err) {
		return
	}
	if s.holdingForGreet(r.Context(), user.ID, agent.ID) {
		msg, err := s.store.CreateOriginMessage(r.Context(), user.ID, thread.ID, "user", author, body, "waiting")
		if s.bad(w, err) {
			return
		}
		if err := s.store.TouchAgentUse(r.Context(), user.ID, agent.ID); err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		if len(announced) > 0 {
			_ = s.store.MarkAnnounced(r.Context(), user.ID, announced)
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
	msg, err := s.store.CreateMessage(r.Context(), user.ID, thread.ID, "user", author, body)
	if s.bad(w, err) {
		return
	}
	if err := s.store.TouchAgentUse(r.Context(), user.ID, agent.ID); err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if len(announced) > 0 {
		_ = s.store.MarkAnnounced(r.Context(), user.ID, announced)
	}
	var run store.Run
	s.withAgent(agent.ID, func() {
		busy, _ := s.store.AgentBusy(r.Context(), user.ID, agent.ID)
		created, cerr := s.store.CreateRun(r.Context(), user.ID, thread.ID, agent.ID)
		if cerr != nil {
			return
		}
		if cerr = s.store.SetMessageRun(r.Context(), user.ID, msg.ID, created.ID); cerr != nil {
			return
		}
		run = created
		if busy {
			return
		}
		// Start runs before this response names the run. The row stays queued
		// until the goroutine marks it streaming, and the event handler does
		// not fail a queued run, so a reader in that gap cannot interrupt it.
		s.runs.Start(runJob(user.ID, thread.ID, agent.ID, run.ID, msg.ID, msg.Body, thread.CastSessionID, s.priorTurns(r.Context(), user.ID, thread.ID, msg.ID)))
	})
	if run.ID == "" {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		av := presentAgent(agent, true, userLocation(user.Timezone))
		loc := userLocation(user.Timezone)
		live := s.paintLive(r.Context(), user, run, av, from(r).CSRF)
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
	target := "/agents/" + url.PathEscape(agent.ID)
	if thread.Kind == "cli" {
		target += "?thread=" + url.QueryEscape(thread.ID)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	p, err := s.settingsView(r, user, sess)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p.EditName = r.URL.Query().Get("edit") == "name"
	if r.URL.Query().Get("notice") == "updated" {
		p.Notice = "Updated to " + p.Update.Running + "."
	} else if n, ok := notices[r.URL.Query().Get("notice")]; ok {
		p.Notice = n
	}
	s.writePage(w, r, http.StatusOK, "settingsMainHX", p)
}

func (s *Server) saveName(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if err := s.store.UpdateName(r.Context(), user.ID, r.FormValue("name")); err != nil {
		p, viewErr := s.settingsView(r, user, sess)
		if viewErr != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		p.EditName = true
		p.FormError = "Enter a name up to 80 characters."
		s.writePage(w, r, http.StatusBadRequest, "settingsMainHX", p)
		return
	}
	user.DisplayName = strings.TrimSpace(r.FormValue("name"))
	if wantsFragment(r) {
		p, err := s.settingsView(r, user, sess)
		if err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		p.Notice = notices["name"]
		p.AcctOOB = true
		w.Header().Set("HX-Push-Url", "/settings")
		s.writePage(w, r, http.StatusOK, "settingsMainHX", p)
		return
	}
	http.Redirect(w, r, "/settings?notice=name", http.StatusSeeOther)
}

func (s *Server) saveTheme(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	theme := r.FormValue("theme")
	err := s.store.UpdateTheme(r.Context(), user.ID, theme)
	if err != nil && wantsFragment(r) && errors.Is(err, store.ErrInvalid) {
		p, viewErr := s.settingsView(r, user, sess)
		if viewErr != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		p.FormError = "Choose a theme."
		s.writePage(w, r, http.StatusBadRequest, "settingsMainHX", p)
		return
	}
	if s.bad(w, err) {
		return
	}
	if wantsFragment(r) {
		user.Theme = theme
		p, viewErr := s.settingsView(r, user, sess)
		if viewErr != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		p.Notice = notices["theme"]
		s.writePage(w, r, http.StatusOK, "settingsMainHX", p)
		return
	}
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

func (s *Server) passwordForm(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	p, err := s.shell(r, user)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p.Page = "password"
	p.Title = "Change password"
	s.writePage(w, r, http.StatusOK, "passwordMainHX", p)
}

func (s *Server) savePassword(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	cur := r.FormValue("current")
	next := r.FormValue("next")
	again := r.FormValue("again")
	fail := func(msg string) {
		p, _ := s.shell(r, user)
		p.Page = "password"
		p.Title = "Change password"
		p.FormError = msg
		s.writePage(w, r, http.StatusBadRequest, "passwordMainHX", p)
	}
	hash, err := s.store.PasswordHash(r.Context(), user.ID)
	if err != nil || !auth.Verify(cur, hash) {
		fail("That password does not match.")
		return
	}
	if len(next) < 12 || len(next) > 1024 {
		fail("Use at least 12 characters.")
		return
	}
	if next != again {
		fail("The new passwords do not match.")
		return
	}
	encoded, err := auth.Hash(next, s.store.Argon())
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	nextSess, err := s.store.ChangePassword(r.Context(), user.ID, sess.ID, encoded)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	maxAge := 0
	if nextSess.Remember {
		maxAge = 30 * 24 * 3600
	}
	s.setCookie(w, cookieSession, seal("session", nextSess.ID, s.key), "/", maxAge)
	clearCookie(w, cookieDevice, "/")
	if wantsFragment(r) {
		w.Header().Set("HX-Redirect", "/settings?notice=password")
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, "/settings?notice=password", http.StatusSeeOther)
}

func (s *Server) stubEmail(w http.ResponseWriter, r *http.Request) {
	s.stub(w, r, "Change email", "Email changes are not available in this version. A later update will send a link to confirm a new address.")
}

func (s *Server) stubKeys(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireUser(w, r); !ok {
		return
	}
	http.Redirect(w, r, "/settings/secrets", http.StatusSeeOther)
}

func (s *Server) stub(w http.ResponseWriter, r *http.Request, title, body string) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	p, err := s.shell(r, user)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p.Page = "stub"
	p.Title = title
	p.StubTitle = title
	p.StubBody = body
	s.writePage(w, r, http.StatusOK, "stubMainHX", p)
}

func (s *Server) sessionsConfirm(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	p, err := s.shell(r, user)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	sv, err := s.sessionSummary(r, user, sess.ID)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p.Sessions = sv
	p.Page = "stub"
	p.Title = "Sign out other sessions"
	if sv.OtherCount == 0 {
		p.StubTitle = "No other sessions"
		p.StubBody = "This browser is the only place you are signed in."
	} else {
		p.StubTitle = sv.Confirm
		p.StubBody = sv.OtherLine
		p.FormError = "confirm-sessions"
	}
	s.writePage(w, r, http.StatusOK, "stubMainHX", p)
}

func (s *Server) sessionsEnd(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if _, err := s.store.SignOutOthers(r.Context(), user.ID, sess.ID, deviceCookie(r)); err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if wantsFragment(r) {
		p, err := s.settingsView(r, user, sess)
		if err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		p.Notice = notices["sessions"]
		w.Header().Set("HX-Push-Url", "/settings")
		s.writePage(w, r, http.StatusOK, "settingsMainHX", p)
		return
	}
	http.Redirect(w, r, "/settings?notice=sessions", http.StatusSeeOther)
}

func (s *Server) newAgent(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if r.URL.Query().Get("advanced") == "1" {
		s.advancedForm(w, r, user)
		return
	}
	s.createChat(w, r, user)
}

func (s *Server) createAgent(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if r.FormValue("form") != "agent" {
		http.Error(w, "Use the setup card to create an agent.\n", http.StatusBadRequest)
		return
	}
	s.saveNewAgent(w, r, user)
}

func (s *Server) createSection(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if _, err := s.store.CreateSection(r.Context(), user.ID, r.FormValue("name")); err != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, back(r), http.StatusSeeOther)
}

func (s *Server) shell(r *http.Request, user store.User) (page, error) {
	// Steward handlers pass the member who owns the bot. The sidebar stays
	// the signed-in person's.
	if su := from(r).User; su != nil && su.ID != "" && su.ID != user.ID {
		user = *su
	}
	p, err := s.fillSidebar(r.Context(), user, from(r).CSRF)
	if err != nil {
		return page{}, err
	}
	s.attachSearch(r, &p)
	s.fillUpdate(r.Context(), user, &p)
	return p, nil
}

// shellOrLite builds a lightweight page struct without sidebar queries when
// the request is an HTMX partial swap that only renders the main pane.
func (s *Server) shellOrLite(r *http.Request, user store.User) (page, error) {
	if wantsFragment(r) {
		loc := userLocation(user.Timezone)
		return page{
			Theme:    user.Theme,
			CSRF:     from(r).CSRF,
			User:     user,
			HasUser:  true,
			Initials: initials(user.DisplayName),
			RoleLine: roleLine(user.Role, user.WorkspaceName),
			PasswordOn: func() string {
				d := monthDay(user.PasswordChangedAt, loc)
				if d == "" {
					return "Password is set"
				}
				return "Last changed " + d
			}(),
		}, nil
	}
	return s.shell(r, user)
}

func (s *Server) fillSidebar(ctx context.Context, user store.User, csrf string) (page, error) {
	sections, err := s.store.ListSections(ctx, user.ID)
	if err != nil {
		return page{}, err
	}
	agents, err := s.store.ListAgents(ctx, user.ID)
	if err != nil {
		return page{}, err
	}
	loc := userLocation(user.Timezone)
	cards, err := s.store.ListGroupCards(ctx, user.ID)
	if err != nil {
		return page{}, err
	}
	folds, err := s.store.FoldedSections(ctx, user.ID)
	if err != nil {
		return page{}, err
	}
	var groupLinks []groupLink
	placed := map[string][]groupLink{}
	for _, row := range cards {
		link := groupLink{
			ID: row.ID, Title: row.Title, Href: "/groups/" + url.PathEscape(row.ID),
			Letter: letter(row.Title), Pinned: row.Pinned, Sub: "Group chat",
		}
		if row.Pinned {
			link.Sub = "Pinned"
		}
		if row.SectionID == "" {
			groupLinks = append(groupLinks, link)
		} else {
			placed[row.SectionID] = append(placed[row.SectionID], link)
		}
	}
	open := map[string]store.OpenRun{}
	if rows, err := s.store.ListOpenRuns(ctx, user.ID); err == nil {
		for _, row := range rows {
			open[row.AgentID] = row
		}
	}
	hasHost := s.hasAnyHost()
	var liveVMs map[string]store.VMSummary
	if hasHost && len(agents) > 0 {
		if m, verr := s.store.ListLiveVMs(ctx, user.ID); verr == nil {
			liveVMs = m
		}
	}
	by := map[string][]agentView{}
	approvals := 0
	for _, a := range agents {
		approvals += a.Approvals
		kind := a.HostKind
		if vm, ok := liveVMs[a.ID]; ok && vm.HostKind != "" {
			kind = vm.HostKind
		}
		region := s.hostMetaFor(kind).RegionLabel
		view := paintAgentWithVM(a, false, loc, region, hasHost, liveVMs)
		row, has := open[a.ID]
		s.decorateAgentWithVM(ctx, user.ID, &view, row, has, liveVMs)
		by[a.SectionID] = append(by[a.SectionID], view)
	}
	shared, err := s.store.ListSharedAgents(ctx, user.ID)
	if err != nil {
		return page{}, err
	}
	var sharedOpen map[string]store.OpenRun
	if len(shared) > 0 {
		sharedOpen, _ = s.store.ListSharedOpenRuns(ctx, user.ID)
	}
	agentsSection := ""
	owned := map[string]bool{}
	for _, sec := range sections {
		owned[sec.ID] = true
		if sec.Kind == "agents" {
			agentsSection = sec.ID
		}
	}
	// ListSharedAgents already sorts pinned first. Bucket in that order so
	// a section keeps it. Own agents stay ahead of shared cards.
	sharedBy := map[string][]agentView{}
	for _, card := range shared {
		row, hasOpen := sharedOpen[card.ID]
		view := s.paintSharedCardWithRun(ctx, card, false, loc, row, hasOpen)
		// Pin is a label, not a move into the Pinned section. An empty or
		// foreign section stays in Agents.
		dest := agentsSection
		if card.PlaceSection != "" && owned[card.PlaceSection] {
			dest = card.PlaceSection
			view.PlaceID = card.PlaceSection
		}
		sharedBy[dest] = append(sharedBy[dest], view)
	}
	var sv []sectionView
	for _, sec := range sections {
		rows := append([]agentView{}, by[sec.ID]...)
		rows = append(rows, sharedBy[sec.ID]...)
		sv = append(sv, sectionView{
			ID: sec.ID, Name: sec.Name, Kind: sec.Kind,
			Agents: rows, Groups: placed[sec.ID], Collapsed: folds[sec.ID],
		})
	}
	p := page{
		Theme:        user.Theme,
		CSRF:         csrf,
		User:         user,
		HasUser:      true,
		Initials:     initials(user.DisplayName),
		Sections:     sv,
		Approvals:    approvals,
		AgentCount:   len(agents),
		Empty:        len(agents) == 0 && len(shared) == 0,
		RoleLine:     roleLine(user.Role, user.WorkspaceName),
		Groups:       groupLinks,
		GroupsFolded: folds["groups"],
		PasswordOn: func() string {
			d := monthDay(user.PasswordChangedAt, loc)
			if d == "" {
				return "Password is set"
			}
			return "Last changed " + d
		}(),
	}
	return p, nil
}

func (p *page) markOn(id string) {
	for i := range p.Sections {
		for j := range p.Sections[i].Agents {
			p.Sections[i].Agents[j].On = p.Sections[i].Agents[j].ID == id
		}
	}
}

func (s *Server) sessionSummary(r *http.Request, user store.User, currentID string) (sessView, error) {
	loc := userLocation(user.Timezone)
	list, err := s.store.ListSessions(r.Context(), user.ID)
	if err != nil {
		return sessView{}, err
	}
	var current store.Session
	var labels []string
	for _, sess := range list {
		if sess.ID == currentID {
			current = sess
			continue
		}
		labels = append(labels, deviceLabel(sess.UserAgent))
	}
	line := "Signed in since " + current.CreatedAt.In(loc).Format("Jan 2") + " · " + deviceLabel(current.UserAgent)
	other := "No other sessions"
	n := len(labels)
	switch n {
	case 0:
	case 1:
		other = "1 other session: " + labels[0]
	default:
		other = strings.TrimSpace(strings.Join([]string{
			itoa(n) + " other sessions:",
			strings.Join(labels, ", "),
		}, " "))
	}
	confirm := "Sign out other sessions?"
	if n == 1 {
		confirm = "Sign out 1 other session?"
	} else if n > 1 {
		confirm = "Sign out " + itoa(n) + " other sessions?"
	}
	return sessView{CurrentLine: line, OtherLine: other, OtherCount: n, Confirm: confirm}, nil
}

func itoa(n int) string {
	return strconv.Itoa(n)
}

func presentMessages(msgs []store.Message, agent agentView, now time.Time, loc *time.Location) []msgView {
	if loc == nil {
		loc = userLocation("")
	}
	now = now.In(loc)
	var out []msgView
	prev := ""
	for _, m := range msgs {
		day := dayLabel(m.CreatedAt, now, loc)
		body := m.Body
		var steps []string
		if m.AuthorKind == "agent" {
			steps = turn.DecodeSteps(m.Steps)
			body = turn.Visible(m.Body, steps)
		}
		v := msgView{ID: m.ID, Author: m.AuthorKind, Body: body, Text: body, Stamp: clockLabel(m.CreatedAt, loc), Day: day, At: m.CreatedAt, Origin: m.Origin, Steps: steps}
		if m.Origin == "routine" && m.AuthorKind == "user" {
			v.Prompt = true
		}
		if m.Origin == "created" || m.Origin == "share" {
			v.Sys = true
		}
		if m.Origin == "setup" {
			v.Hide = true
		}
		if m.Origin == "waiting" {
			v.Waiting = true
		}
		if m.Origin == "greet" {
			v.Pre = true
		}
		if desktopCard(m.Origin, body) {
			v.Desktop = true
		}
		// A relay row holds the prompt for the chief's next turn. The
		// specialist's words stay on the agent thread the owner can open.
		// A reaction row collapsed into a reaction pill on the user message.
		if m.Origin == "relay" || m.Origin == "mention" || m.Origin == "reaction" {
			v.Hide = true
		}
		if m.AuthorKind == "user" && !v.Prompt {
			text, lines, names := splitUserBody(m.Body)
			v.Text = text
			v.PathLines = lines
			for _, name := range names {
				v.Chips = append(v.Chips, chipView{Name: name})
			}
		}
		if m.AuthorKind == "system" {
			if card, ok := cliCard(m.Body, m.ID); ok {
				v.HasCard = true
				v.Card = card
			}
		}
		if day != "" && day != prev {
			v.ShowDay = true
			prev = day
		}
		if m.AuthorKind != "user" {
			v.Color = agent.Color
			v.Letter = agent.Letter
		} else if !v.Prompt && store.ValidAgentColor(agent.Color) {
			v.Color = agent.Color
		}
		fillMessage(&v)
		out = append(out, v)
	}
	return out
}

// chatApprovals drops cards Always approve settled on its own.
// The thread keeps a card only when a person had to decide that call.
func chatApprovals(cards []cardView) []cardView {
	n := 0
	for _, card := range cards {
		if !card.Grant {
			n++
		}
	}
	if n == len(cards) {
		return cards
	}
	out := make([]cardView, 0, n)
	for _, card := range cards {
		if card.Grant {
			continue
		}
		out = append(out, card)
	}
	return out
}

func weaveCards(msgs []msgView, cards []cardView, live map[string]bool) []msgView {
	var kept []cardView
	for _, card := range cards {
		if card.Grant || live[card.RunID] {
			continue
		}
		kept = append(kept, card)
	}
	if len(kept) == 0 {
		return msgs
	}
	var out []msgView
	i := 0
	for _, card := range kept {
		for i < len(msgs) && (msgs[i].At == "" || msgs[i].At <= card.At) {
			out = append(out, msgs[i])
			i++
		}
		out = append(out, msgView{HasCard: true, Card: card, At: card.At})
	}
	out = append(out, msgs[i:]...)
	return out
}

func foldableApproval(m msgView) bool {
	return m.HasCard && !m.Card.Secret && m.Card.Fold != "" && !m.Card.Pending
}

// approvalGap is filler that can sit between settled approval cards and still
// allow them to collapse, such as a short agent note between tool approvals.
func approvalGap(m msgView) bool {
	if m.Hide || m.Sys || m.Prompt || m.Marker {
		return true
	}
	return m.Author == "agent"
}

// groupFoldedApprovals merges consecutive settled approval cards in chat into
// one accordion that shows N approvals until expanded.
func groupFoldedApprovals(msgs []msgView) []msgView {
	if len(msgs) == 0 {
		return msgs
	}
	var out []msgView
	i := 0
	for i < len(msgs) {
		if !foldableApproval(msgs[i]) {
			out = append(out, msgs[i])
			i++
			continue
		}
		j := i
		var cards []cardView
		var trailing []msgView
		showDay := msgs[i].ShowDay
		at := msgs[i].At
		for j < len(msgs) {
			if foldableApproval(msgs[j]) {
				cards = append(cards, msgs[j].Card)
				j++
				continue
			}
			if len(cards) > 0 && approvalGap(msgs[j]) {
				k := j + 1
				for k < len(msgs) && approvalGap(msgs[k]) {
					k++
				}
				if k < len(msgs) && foldableApproval(msgs[k]) {
					j++
					continue
				}
				trailing = append(trailing, msgs[j])
				j++
				continue
			}
			break
		}
		if len(cards) < 2 {
			if len(cards) == 1 {
				out = append(out, msgView{HasCard: true, Card: cards[0], ShowDay: showDay, At: at})
			}
			out = append(out, trailing...)
			i = j
			continue
		}
		out = append(out, msgView{HasCardGroup: true, CardGroup: cards, ShowDay: showDay, At: at})
		out = append(out, trailing...)
		i = j
	}
	return out
}

func (s *Server) missing(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	if err == store.ErrNotFound {
		writeText(w, http.StatusNotFound, "Not found\n")
		return true
	}
	writeText(w, http.StatusInternalServerError, "Error\n")
	return true
}

func (s *Server) bad(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	if err == store.ErrInvalid {
		writeText(w, http.StatusBadRequest, "Bad request\n")
		return true
	}
	if err == store.ErrNotFound {
		writeText(w, http.StatusNotFound, "Not found\n")
		return true
	}
	writeText(w, http.StatusInternalServerError, "Error\n")
	return true
}

var notices = map[string]string{
	"name":        "Name saved.",
	"password":    "Password changed.",
	"sessions":    "Other sessions were signed out.",
	"two-factor":  "Two-factor is on. A code is required when you sign in on a new device.",
	"update":      "Saved.",
	"theme":       "Theme saved.",
	"revoked":     "Invite revoked.",
	"role":        "Role saved.",
	"access":      "Access saved.",
	"removed":     "Removed from this workspace.",
	"unshared":    "That chat is no longer shared with you.",
	"skill_saved": "Skill saved to the agent bundle.",
}

func wantsFragment(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true"
}

func (s *Server) writePage(w http.ResponseWriter, r *http.Request, status int, frag string, p page) {
	name := "app"
	if wantsFragment(r) {
		name = frag
	}
	s.render(w, status, name, finish(p))
}

// homeAgentID picks the chat home opens.
// The viewer's own bot wins a tie and wins when both sides are unused.
// A shared chat that was opened beats an own bot that never was.
// With no own bot, the newest shared use wins, then the newest grant.
func (s *Server) homeAgentID(ctx context.Context, userID string) (string, error) {
	own, ownErr := s.store.PreferredAgent(ctx, userID)
	if ownErr != nil && !errors.Is(ownErr, store.ErrNotFound) {
		return "", ownErr
	}
	shares, err := s.store.ListSharedAgents(ctx, userID)
	if err != nil {
		return "", err
	}
	var best store.SharedAgent
	have := false
	for _, card := range shares {
		if !have || shareBeats(card, best) {
			best = card
			have = true
		}
	}
	if ownErr != nil {
		if !have {
			return "", store.ErrNotFound
		}
		return best.ID, nil
	}
	if have && best.LastUsedAt != "" && (own.LastUsedAt == "" || best.LastUsedAt > own.LastUsedAt) {
		return best.ID, nil
	}
	return own.ID, nil
}

func shareBeats(a, b store.SharedAgent) bool {
	if a.LastUsedAt != b.LastUsedAt {
		return a.LastUsedAt > b.LastUsedAt
	}
	if a.LastUsedAt == "" && a.SharedAt != b.SharedAt {
		return a.SharedAt > b.SharedAt
	}
	return false
}

// paintSharedChat shows the owner's primary chat to a grantee.
// It does not greet, resume, or open the creator panels.
func (s *Server) paintSharedChat(w http.ResponseWriter, r *http.Request, user store.User) {
	owner, agent, err := s.store.TeamAccess(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	dm, err := s.store.TeamDM(r.Context(), user.ID, agent.ID)
	if s.missing(w, err) {
		return
	}
	// A rejected thread must not count as opening the chat. Home ranks a
	// non-empty place stamp ahead of an unused bot the viewer owns.
	if thread := r.URL.Query().Get("thread"); thread != "" && thread != dm.ID {
		s.missing(w, store.ErrNotFound)
		return
	}
	if err := s.store.TouchSharedUse(r.Context(), user.ID, agent.ID); err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p, err := s.shell(r, user)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	// An empty PlaceID is the Agents bucket. That section can also hold an
	// explicit place, so the header must not append the Agents name.
	p.SharePlace = "Shared"
found:
	for _, sec := range p.Sections {
		for _, a := range sec.Agents {
			if a.ID != agent.ID || !a.Shared {
				continue
			}
			name := ""
			if a.PlaceID != "" {
				name = sectionName(p, a.PlaceID)
			}
			p.SharePinned = a.Sub == "Pinned"
			p.ShareSection = a.PlaceID
			p.SharePlace = groupPlace("Shared", p.SharePinned, name)
			break found
		}
	}
	loc := userLocation(user.Timezone)
	// The viewer id misses the owner's machine, so this paint does not probe it.
	p.Agent = s.paintAgent(r.Context(), user.ID, agent, true, loc)
	p.HasAgent = true
	p.Shared = true
	p.Page = "chat"
	p.Tab = "chat"
	p.Title = agent.Name
	p.ThreadID = dm.ID
	p.OtherApprovals = p.Approvals
	p.markOn(agent.ID)
	if n, ok := notices[r.URL.Query().Get("notice")]; ok {
		p.Notice = n
	}
	if _, err := s.store.LiveVM(r.Context(), owner.ID, agent.ID); errors.Is(err, store.ErrNotFound) {
		p.SharedNoMachine = true
	}
	if s.replacing(r.Context(), owner.ID, agent.ID) {
		p.Replace.Lock = true
	}
	msgs, err := s.store.ListMessages(r.Context(), owner.ID, dm.ID)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p.Messages = presentMessages(msgs, p.Agent, s.store.Now(), loc)
	s.nameHumanLines(r.Context(), dm.Kind, msgs, p.Messages)
	csrf := from(r).CSRF
	p.Lives = s.loadLives(r, owner, dm.ID, p.Agent)
	for i := range p.Lives {
		// loadLives presents with the account that owns the run.
		// "you" is the person reading this page.
		if rows, err := s.store.ListRunApprovals(r.Context(), owner.ID, p.Lives[i].RunID); err == nil {
			cards := make([]cardView, 0, len(rows))
			for _, row := range rows {
				cards = append(cards, s.presentApproval(r.Context(), row, user, csrf))
			}
			for _, card := range p.Lives[i].Cards {
				if creatorCardKind(card) != "" {
					cards = append(cards, card)
				}
			}
			p.Lives[i].Cards = chatApprovals(cards)
		}
		p.Lives[i] = stripLive(p.Lives[i])
	}
	liveRuns := map[string]bool{}
	var pollRun string
	for _, lv := range p.Lives {
		if lv.Failed {
			continue
		}
		liveRuns[lv.RunID] = true
		pollRun = lv.RunID
	}
	var cards []cardView
	if rows, err := s.store.ListThreadApprovals(r.Context(), owner.ID, dm.ID); err == nil {
		for _, row := range rows {
			cards = append(cards, s.presentApproval(r.Context(), row, user, csrf))
		}
	}
	if len(p.Lives) == 0 {
		cards = append(cards, s.connectCardViews(r.Context(), owner, agent.ID, csrf)...)
		cards = append(cards, s.secretDeleteViews(r.Context(), owner, agent.ID, csrf)...)
		cards = append(cards, s.secretCardViews(r.Context(), owner, agent.ID, csrf)...)
	}
	p.Messages = stripCreatorCards(groupFoldedApprovals(weaveCards(p.Messages, cards, liveRuns)))
	s.attachReactions(r.Context(), owner.ID, dm.ID, []store.Agent{agent}, p.Messages)
	if !p.Replace.Lock {
		attachEmojiPickers(p.Messages, "/agents/"+url.PathEscape(agent.ID)+"/emoji-reply", "#msgs", "beforeend", csrf, dm.ID)
	}
	since := ""
	if len(msgs) > 0 {
		since = msgs[len(msgs)-1].ID
	}
	p.Poll = feedPath(agent.ID, since, pollRun)
	p.ShareOwner = strings.TrimSpace(owner.DisplayName)
	if p.ShareOwner == "" {
		p.ShareOwner = "The owner"
	}
	p.ShareJob = strings.TrimSpace(agent.Description)
	p.ShareModel = modelLabel(agent.Model)
	if p.ShareModel == "" {
		p.ShareModel = "No model saved"
	}
	// A stored creator tab must not open machine, secrets, or files.
	if panelPartial(r) || r.URL.Query().Get("panel") == "share" {
		p.Panel = "share"
		p.Pane = true
	}
	if panelPartial(r) {
		_ = s.render(w, http.StatusOK, "sharePane", p)
		return
	}
	if switchPartial(r) {
		_ = s.render(w, http.StatusOK, "stage", finish(p))
		return
	}
	_ = s.render(w, http.StatusOK, "app", finish(p))
}

// nameHumanLines labels a direct chat once more than one person has spoken.
// A single author stays unlabeled. A missing account is a former member.
func (s *Server) nameHumanLines(ctx context.Context, kind string, msgs []store.Message, views []msgView) {
	if kind != "dm" || len(msgs) != len(views) {
		return
	}
	seen := map[string]bool{}
	var ids []string
	for _, m := range msgs {
		if m.AuthorKind != "user" || seen[m.AuthorID] {
			continue
		}
		seen[m.AuthorID] = true
		ids = append(ids, m.AuthorID)
	}
	if len(ids) < 2 {
		return
	}
	users, _ := s.store.GetUsersByIDs(ctx, ids)
	names := make(map[string]string, len(ids))
	for _, id := range ids {
		names[id] = "Former member"
		if u, ok := users[id]; ok && strings.TrimSpace(u.DisplayName) != "" {
			names[id] = strings.TrimSpace(u.DisplayName)
		}
	}
	for i, m := range msgs {
		if m.AuthorKind != "user" {
			continue
		}
		views[i].Name = names[m.AuthorID]
	}
}

// safeRelativePath validates that raw is an origin-relative path (starting with
// a single "/", containing no backslashes or control characters, and carrying no
// scheme or host) and falls back to fallback otherwise.
func safeRelativePath(raw, fallback string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return fallback
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c < 0x20 || c == 0x7f || c == '\\' {
			return fallback
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return fallback
	}
	if !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") || strings.Contains(u.Path, "\\") {
		return fallback
	}
	return u.RequestURI()
}

func back(r *http.Request) string {
	ref := strings.TrimSpace(r.Referer())
	if ref == "" || strings.Contains(ref, "\\") {
		return "/"
	}
	u, err := url.Parse(ref)
	if err != nil {
		return "/"
	}
	if u.Scheme != "" && !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return "/"
	}
	if u.Host != "" && !strings.EqualFold(u.Host, r.Host) {
		return "/"
	}
	return safeRelativePath(u.RequestURI(), "/")
}
