package web

import (
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/scott/castbot/internal/desksock"
	"github.com/scott/castbot/internal/host"
)

const (
	deskYours  = "You have the computer."
	deskBack   = "You gave the computer back."
	deskClosed = "The computer is not open."
	deskCard   = "The computer is yours. Finish the step, then give it back. Do not paste a password into the chat."

	browserYours  = "You have the browser."
	browserBack   = "You gave the browser back."
	browserClosed = "The browser is not open."
	browserCard   = "The browser is yours. Finish the step, then give it back. Do not paste a password into the chat."
)

func (s *Server) deskCopy(kind, size string) (yours, back, closed, card string) {
	if s.isBrowserOnlyFor(kind, size) {
		return browserYours, browserBack, browserClosed, browserCard
	}
	return deskYours, deskBack, deskClosed, deskCard
}

func (s *Server) desktopLive(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) || r.Header.Get("Sec-Fetch-Site") == "same-site" {
		writeText(w, http.StatusForbidden, "Forbidden\n")
		return
	}
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	if !s.supportsBrowserFor(agent.HostKind, agent.Size) {
		writeText(w, http.StatusNotFound, "Not found\n")
		return
	}
	_, _, closedCopy, _ := s.deskCopy(agent.HostKind, agent.Size)
	if !desksock.UpgradeRequested(r) {
		writeText(w, http.StatusBadRequest, "Bad request\n")
		return
	}
	if _, ok := w.(http.Hijacker); !ok {
		writeText(w, http.StatusBadRequest, "Bad request\n")
		return
	}
	h, endpoint, token, err := s.desktopGuest(r, user.ID, r.PathValue("id"))
	if err != nil {
		writeText(w, http.StatusServiceUnavailable, closedCopy+"\n")
		return
	}
	guest, err := h.DialDesktop(r.Context(), endpoint, token)
	if err != nil {
		writeText(w, http.StatusServiceUnavailable, closedCopy+"\n")
		return
	}
	browser, err := desksock.Hijack(w, r)
	if err != nil {
		guest.Close()
		return
	}
	desksock.Splice(browser, guest)
}

func (s *Server) desktopControl(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	agent, err := s.store.GetAgent(r.Context(), user.ID, id)
	if s.missing(w, err) {
		return
	}
	if !s.supportsBrowserFor(agent.HostKind, agent.Size) {
		writeText(w, http.StatusNotFound, "Not found\n")
		return
	}
	action := r.FormValue("action")
	if action != "take" && action != "release" {
		writeText(w, http.StatusBadRequest, "Bad request\n")
		return
	}
	yoursCopy, backCopy, closedCopy, _ := s.deskCopy(agent.HostKind, agent.Size)
	held := action == "take"
	note := yoursCopy
	desk := "yours"
	if !held {
		note = backCopy
		desk = "back"
	}
	h, endpoint, token, err := s.desktopGuest(r, user.ID, id)
	if err != nil || h.HoldDesktop(r.Context(), endpoint, token, held) != nil {
		note = closedCopy
		desk = "closed"
		held = false
	} else if !held {
		s.noteGaveBack(r, user.ID, id, backCopy)
	}
	if r.Header.Get("HX-Request") == "true" {
		writeDeskNote(w, held, note)
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(id)+"?panel=computer&desk="+desk, http.StatusSeeOther)
}

func (s *Server) desktopVision(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	agent, err := s.store.GetAgent(r.Context(), user.ID, id)
	if s.missing(w, err) {
		return
	}
	if !s.supportsBrowserFor(agent.HostKind, agent.Size) {
		writeText(w, http.StatusNotFound, "Not found\n")
		return
	}
	enabled := r.FormValue("enabled") == "1"
	if err := s.store.SetAgentVisionSnapshots(r.Context(), user.ID, id, enabled); err != nil {
		if s.missing(w, err) {
			return
		}
		writeText(w, http.StatusInternalServerError, "Error\n")
		return
	}
	if b, berr := s.store.LatestBundle(r.Context(), user.ID, id); berr == nil {
		_ = s.scheduleBundleReload(r.Context(), user.ID, id, b.Version)
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(id)+"?panel=computer", http.StatusSeeOther)
}

func (s *Server) desktopHandback(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.machineUser(w, r)
	if !ok {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
	id := r.PathValue("id")
	card := deskCard
	if agent, err := s.store.GetAgent(r.Context(), userID, id); err == nil {
		_, _, _, card = s.deskCopy(agent.HostKind, agent.Size)
	}
	thread, err := s.store.DMThread(r.Context(), userID, id)
	if s.missing(w, err) {
		return
	}
	if _, err := s.store.CreateOriginMessage(r.Context(), userID, thread.ID, "system", "system", card, "desktop"); err != nil {
		writeText(w, http.StatusInternalServerError, "Error\n")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, `{"ok":true}`)
}

func (s *Server) noteGaveBack(r *http.Request, userID, agentID, text string) {
	thread, err := s.store.DMThread(r.Context(), userID, agentID)
	if err != nil {
		return
	}
	_, _ = s.store.CreateMessage(r.Context(), userID, thread.ID, "system", "system", text)
}

func writeDeskNote(w http.ResponseWriter, held bool, text string) {
	flag := "0"
	if held {
		flag = "1"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, `<p class="note" id="desk-note" data-held="`+flag+`">`+html.EscapeString(text)+`</p>`)
}

// desktopGuest wakes a paused machine the same way a chat reply does, then
// returns the address and token for the computer socket.
func (s *Server) desktopGuest(r *http.Request, userID, agentID string) (host.AgentHost, string, string, error) {
	agent, err := s.store.GetAgent(r.Context(), userID, agentID)
	if err != nil || !s.supportsBrowserFor(agent.HostKind, agent.Size) {
		return nil, "", "", host.ErrGuest
	}
	if s.replacing(r.Context(), userID, agentID) {
		return nil, "", "", errReplace
	}
	vm, err := s.store.LiveVM(r.Context(), userID, agentID)
	if err != nil {
		return nil, "", "", err
	}
	h, _, _ := s.hostConfigForVM(agent, vm)
	if h == nil {
		return nil, "", "", host.ErrGuest
	}
	endpoint, token, err := s.store.VMCredentials(r.Context(), userID, agentID)
	if err != nil {
		return nil, "", "", err
	}
	facts, werr := s.wakeForWork(r.Context(), h, userID, agentID, vm, endpoint, token, vm.State, false)
	if werr != nil {
		return nil, "", "", werr
	}
	if facts.State != "" {
		vm.State = facts.State
	}
	if facts.Endpoint != "" {
		endpoint = facts.Endpoint
	}
	if facts.WasPaused {
		if facts.State != "running" {
			return nil, "", "", host.ErrGuest
		}
		s.fireAfterRun(r.Context(), userID, agentID)
		endpoint, token, err = s.store.VMCredentials(r.Context(), userID, agentID)
		if err != nil {
			return nil, "", "", err
		}
	}
	if vm.State != "running" && vm.State != "paused" {
		return nil, "", "", host.ErrGuest
	}
	if endpoint == "" || token == "" {
		return nil, "", "", host.ErrGuest
	}
	return h, endpoint, token, nil
}

// The handback card is the only desktop origin the thread renders as a card.
func desktopCard(origin, body string) bool {
	return origin == "desktop" && (strings.Contains(body, "The computer is yours") || strings.Contains(body, "The browser is yours"))
}
