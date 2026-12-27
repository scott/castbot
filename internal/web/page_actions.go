package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	pagedoc "github.com/scott/castbot/internal/page"
	"github.com/scott/castbot/internal/store"
)

const (
	pageActionRateLimit  = 10
	pageActionRateWindow = time.Minute
	maxPageActionPrompt  = 4000
)

func (s *Server) allowPageActionRate(pageID, userID string) (bool, int) {
	key := pageID + ":" + userID
	now := s.store.Now()
	cutoff := now.Add(-pageActionRateWindow)
	s.pageActMu.Lock()
	defer s.pageActMu.Unlock()
	if s.pageActRates == nil {
		s.pageActRates = map[string][]time.Time{}
	}
	if len(s.pageActRates) > 1000 {
		for k, times := range s.pageActRates {
			if kept := trimWindow(times, cutoff); len(kept) == 0 {
				delete(s.pageActRates, k)
			} else {
				s.pageActRates[k] = kept
			}
		}
	}
	kept := trimWindow(s.pageActRates[key], cutoff)
	if len(kept) >= pageActionRateLimit {
		s.pageActRates[key] = kept
		wait := int(kept[0].Add(pageActionRateWindow).Sub(now).Seconds()) + 1
		if wait < 1 {
			wait = 1
		}
		return false, wait
	}
	s.pageActRates[key] = append(kept, now)
	return true, 0
}

// appPageAction invokes one validated action block on an in-app hosted page.
// Public /p/{token} links never expose or execute this route.
func (s *Server) appPageAction(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	token := r.PathValue("token")
	actionID := strings.TrimSpace(r.PathValue("actionId"))
	row, err := s.store.PageForUser(r.Context(), user.ID, token)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "Not found\n", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}

	isOwner := user.ID == row.UserID
	if !isOwner {
		if !row.AllowMemberActions || user.WorkspaceID != row.WorkspaceID {
			s.writePageActionResult(w, r, http.StatusForbidden, row.Token, false, "Only the page owner can run actions on this page.", "")
			return
		}
	}

	if allowed, retry := s.allowPageActionRate(row.ID, user.ID); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		s.writePageActionResult(w, r, http.StatusTooManyRequests, row.Token, false, "Too many actions on this page. Try again in a moment.", "")
		return
	}

	doc, err := pagedoc.Parse(row.Body)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	var action *pagedoc.Block
	for i := range doc.Blocks {
		if doc.Blocks[i].Type == "action" && doc.Blocks[i].ID == actionID {
			action = &doc.Blocks[i]
			break
		}
	}
	if action == nil {
		http.Error(w, "Not found\n", http.StatusNotFound)
		return
	}

	values, valErr := validatePageActionFields(r, action.Fields)
	if valErr != "" {
		s.writePageActionResult(w, r, http.StatusBadRequest, row.Token, false, valErr, "")
		return
	}

	switch action.Target {
	case "agent":
		prompt := renderPageActionPrompt(action.Prompt, action.Fields, values, row.Title)
		threadHref, errMsg, status := s.runPageAgentAction(r.Context(), row, user, isOwner, prompt)
		if errMsg != "" {
			s.writePageActionResult(w, r, status, row.Token, false, errMsg, "")
			return
		}
		s.writePageActionResult(w, r, http.StatusOK, row.Token, true, "Action sent to agent.", threadHref)
	case "routine":
		runHref, errMsg, status := s.runPageRoutineAction(r.Context(), row, user, isOwner, action.RoutineID, action.Title, action.Fields, values)
		if errMsg != "" {
			s.writePageActionResult(w, r, status, row.Token, false, errMsg, "")
			return
		}
		s.writePageActionResult(w, r, http.StatusOK, row.Token, true, "Routine triggered.", runHref)
	default:
		http.Error(w, "Not found\n", http.StatusNotFound)
	}
}

func validatePageActionFields(r *http.Request, fields []pagedoc.ActionField) (map[string]string, string) {
	out := make(map[string]string, len(fields))
	for _, f := range fields {
		raw := r.FormValue("f_" + f.ID)
		switch f.Kind {
		case "text":
			val := cleanPageFieldText(raw)
			if f.Required && val == "" {
				return nil, f.Label + " is required."
			}
			maxLen := f.MaxLength
			if maxLen <= 0 || maxLen > pagedoc.MaxActionFieldText {
				maxLen = 200
			}
			if utf8.RuneCountInString(val) > maxLen {
				return nil, f.Label + " is too long (max " + strconv.Itoa(maxLen) + " characters)."
			}
			out[f.ID] = val
		case "select":
			val := strings.TrimSpace(raw)
			if val == "" {
				if f.Required {
					return nil, "Choose an option for " + f.Label + "."
				}
				out[f.ID] = ""
				continue
			}
			matched := false
			for _, opt := range f.Options {
				if opt == val {
					matched = true
					break
				}
			}
			if !matched {
				return nil, "Choose a valid option for " + f.Label + "."
			}
			out[f.ID] = val
		case "checkbox":
			checked := raw == "1" || strings.EqualFold(raw, "true") || strings.EqualFold(raw, "on")
			if f.Required && !checked {
				return nil, f.Label + " must be checked."
			}
			if checked {
				out[f.ID] = "yes"
			} else {
				out[f.ID] = "no"
			}
		}
	}
	return out, ""
}

func cleanPageFieldText(raw string) string {
	raw = strings.ToValidUTF8(strings.TrimSpace(raw), "")
	var b strings.Builder
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			if r == '\t' || r == '\n' || r == '\r' {
				b.WriteByte(' ')
			}
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func renderPageActionPrompt(tmpl string, fields []pagedoc.ActionField, values map[string]string, pageTitle string) string {
	prompt := strings.TrimSpace(tmpl)
	used := map[string]bool{}
	for _, f := range fields {
		token := "{{" + f.ID + "}}"
		if strings.Contains(prompt, token) {
			prompt = strings.ReplaceAll(prompt, token, values[f.ID])
			used[f.ID] = true
		}
	}
	var extra []string
	for _, f := range fields {
		if !used[f.ID] && values[f.ID] != "" {
			extra = append(extra, f.Label+": "+values[f.ID])
		}
	}
	var b strings.Builder
	b.WriteString("[Page action from \"")
	b.WriteString(cleanPageFieldText(pageTitle))
	b.WriteString("\"]\n")
	b.WriteString(prompt)
	if len(extra) > 0 {
		b.WriteString("\n\nSubmitted values:\n")
		for _, line := range extra {
			b.WriteString("- ")
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return cutBytes(strings.TrimSpace(b.String()), maxPageActionPrompt)
}

func (s *Server) runPageAgentAction(ctx context.Context, row store.Page, caller store.User, isOwner bool, prompt string) (href, errMsg string, status int) {
	if s.replacing(ctx, row.UserID, row.AgentID) {
		return "", "This agent's machine is currently being replaced. Try again shortly.", http.StatusConflict
	}
	dm, err := s.store.DMThread(ctx, row.UserID, row.AgentID)
	if err != nil {
		return "", "The owning agent is unavailable.", http.StatusNotFound
	}
	origin := "page_action"
	authorID := row.UserID
	if !isOwner {
		origin = "page_action_member"
		authorID = caller.ID
	}
	msg, err := s.store.CreateOriginMessage(ctx, row.UserID, dm.ID, "user", authorID, prompt, origin)
	if err != nil {
		return "", "Could not send action to agent.", http.StatusInternalServerError
	}
	var runRow store.Run
	s.withAgent(row.AgentID, func() {
		busy, _ := s.store.AgentBusy(ctx, row.UserID, row.AgentID)
		created, cerr := s.store.CreateRun(ctx, row.UserID, dm.ID, row.AgentID)
		if cerr != nil {
			return
		}
		if cerr = s.store.SetMessageRun(ctx, row.UserID, msg.ID, created.ID); cerr != nil {
			return
		}
		runRow = created
		if busy {
			return
		}
		s.runs.Start(runJob(row.UserID, dm.ID, row.AgentID, runRow.ID, msg.ID, msg.Body, dm.CastSessionID, s.priorTurns(ctx, row.UserID, dm.ID, msg.ID)))
	})
	if runRow.ID == "" {
		return "", "Could not start agent run.", http.StatusInternalServerError
	}
	if isOwner {
		return "/agents/" + url.PathEscape(row.AgentID) + "?thread=" + url.QueryEscape(dm.ID), "", http.StatusOK
	}
	// Only link to the shared agent chat if this workspace member already has access to the agent.
	if _, _, terr := s.store.TeamAccess(ctx, caller.ID, row.AgentID); terr == nil {
		return "/agents/" + url.PathEscape(row.AgentID), "", http.StatusOK
	}
	return "", "", http.StatusOK
}

func (s *Server) runPageRoutineAction(ctx context.Context, row store.Page, caller store.User, isOwner bool, routineID, actionTitle string, fields []pagedoc.ActionField, values map[string]string) (href, errMsg string, status int) {
	routine, err := s.store.GetLiveRoutine(ctx, row.UserID, routineID)
	if err != nil || routine.AgentID != row.AgentID {
		return "", "The linked routine could not be found on this agent.", http.StatusNotFound
	}
	if isOwner {
		rr, err := s.store.ClaimManual(ctx, row.UserID, routine.ID)
		if err == store.ErrRoutineBusy {
			return "", "This routine already has a run in progress.", http.StatusConflict
		}
		if err != nil {
			return "", "Could not trigger routine.", http.StatusInternalServerError
		}
		if rr.Launch {
			s.launchRoutine(ctx, rr)
			if fresh, ferr := s.store.GetRoutineRun(ctx, row.UserID, rr.ID); ferr == nil && fresh.ThreadID != "" {
				return "/agents/" + url.PathEscape(row.AgentID) + "?thread=" + url.QueryEscape(fresh.ThreadID), "", http.StatusOK
			}
		}
		return routineDetailPath(row.AgentID, routine.ID), "", http.StatusOK
	}
	// Non-owner workspace member: start as an untrusted page_action_member turn so
	// owner-scoped tools remain strictly blocked by turn_auth.go.
	prompt := renderPageActionPrompt(routine.Prompt, fields, values, row.Title+" / "+actionTitle)
	return s.runPageAgentAction(ctx, row, caller, false, prompt)
}

func (s *Server) writePageActionResult(w http.ResponseWriter, r *http.Request, status int, token string, ok bool, message, href string) {
	if r.Header.Get("HX-Request") == "true" {
		cls := "hosted-act-res ok"
		role := "status"
		if !ok {
			cls = "hosted-act-res err"
			role = "alert"
		}
		var b strings.Builder
		b.WriteString(`<div class="`)
		b.WriteString(cls)
		b.WriteString(`" role="`)
		b.WriteString(role)
		b.WriteString(`"><span>`)
		b.WriteString(html.EscapeString(message))
		b.WriteString(`</span>`)
		if ok && href != "" {
			b.WriteString(` <a class="link" href="`)
			b.WriteString(html.EscapeString(href))
			b.WriteString(`">Open thread</a>`)
		}
		b.WriteString(`</div>`)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(b.String()))
		return
	}
	if !ok {
		http.Error(w, message+"\n", status)
		return
	}
	if href != "" {
		http.Redirect(w, r, href, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/pages/"+url.PathEscape(token)+"?notice=action", http.StatusSeeOther)
}
