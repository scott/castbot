package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/scott/castbot/internal/cron"
	"github.com/scott/castbot/internal/run"
	"github.com/scott/castbot/internal/store"
)

func (s *Server) schedulerLoop() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var minute string
	for {
		select {
		case <-s.base.Done():
			return
		case <-tick.C:
			if s.sweepPause.Load() {
				continue
			}
			now := s.store.Now().UTC().Format("2006-01-02T15:04")
			if now == minute {
				continue
			}
			minute = now
			s.Tick(s.base)
			if s.emailPolling.CompareAndSwap(false, true) {
				s.loopWG.Add(1)
				go func() {
					defer s.loopWG.Done()
					defer s.emailPolling.Store(false)
					s.PollEmailTriggers(s.base)
				}()
			}
		}
	}
}

// Tick claims due routines and starts the ones the agent can run now.
// Tests advance the store clock and call Tick. The loop does not use the wall clock.
func (s *Server) Tick(ctx context.Context) {
	rows, err := s.store.ClaimDue(ctx)
	if err != nil {
		return
	}
	for _, row := range rows {
		if row.Launch {
			s.launchRoutine(ctx, row)
		}
	}
	extra, err := s.store.UnstartedRoutineRuns(ctx)
	if err != nil {
		return
	}
	for _, row := range extra {
		s.launchRoutine(ctx, row)
	}
}

func (s *Server) launchRoutine(ctx context.Context, row store.RoutineRun) {
	s.withAgent(row.AgentID, func() {
		s.launchLocked(ctx, row)
	})
}

func (s *Server) launchLocked(ctx context.Context, row store.RoutineRun) {
	if ctx.Err() != nil || (s.base != nil && s.base.Err() != nil) {
		return
	}
	// withAgent is held by the caller. The busy check and BeginRoutineExecution
	// therefore cannot interleave with a chat post on this agent.
	// A queued chat run is not a reason to stop: that chat is waiting for this claim.
	// A reply this process is already streaming, or a streaming row left from before
	// a restart, parks the slot instead of starting a second run.
	if s.replacing(ctx, row.UserID, row.AgentID) {
		_ = s.store.DeferRoutineRun(ctx, row.UserID, row.ID, store.RoutineHeld, "Waits for the machine replacement")
		return
	}
	if s.runs.WatchingAgent(row.AgentID) {
		_ = s.store.DeferRoutineRun(ctx, row.UserID, row.ID, store.RoutineQueued, "Waits for the reply in progress")
		return
	}
	rr, th, runRow, err := s.store.BeginRoutineExecution(ctx, row.UserID, row.ID)
	if err != nil {
		return
	}
	routine, err := s.store.GetRoutine(ctx, row.UserID, rr.RoutineID)
	if err != nil {
		return
	}
	promptText := routine.Prompt
	origin := "routine"
	if rr.Source == store.RoutineSourceWebhook {
		origin = "webhook"
		promptText = buildWebhookPrompt(routine.Prompt, rr.TriggerMetaJSON)
	} else if rr.Source == store.RoutineSourceEmail {
		origin = "email"
		promptText = buildEmailPrompt(routine.Prompt, rr.TriggerMetaJSON)
	}
	msg, err := s.store.CreateOriginMessage(ctx, row.UserID, th.ID, "user", row.UserID, promptText, origin)
	if err != nil {
		return
	}
	if err := s.store.SetMessageRun(ctx, row.UserID, msg.ID, runRow.ID); err != nil {
		return
	}
	s.runs.Start(runJob(row.UserID, th.ID, row.AgentID, runRow.ID, msg.ID, promptText, th.CastSessionID, nil))
}

func (s *Server) promoteAgent(ctx context.Context, userID, agentID string) {
	s.withAgent(agentID, func() {
		if s.replacing(ctx, userID, agentID) {
			return
		}
		if runRow, ok, err := s.store.NextQueuedRun(ctx, userID, agentID); err == nil && ok && !s.runs.Watching(runRow.ID) {
			s.startQueued(ctx, runRow)
			return
		}
		if rr, ok, err := s.store.PromoteRoutine(ctx, userID, agentID); err == nil && ok {
			s.launchLocked(ctx, rr)
		}
	})
}

func (s *Server) startQueued(ctx context.Context, runRow store.Run) {
	if s.startHandoffQueued(ctx, runRow) {
		return
	}
	msg, err := s.store.UserMessageForRun(ctx, runRow.UserID, runRow.ID)
	if err != nil {
		return
	}
	full, err := s.store.GetMessage(ctx, runRow.UserID, msg.ID)
	if err != nil {
		return
	}
	text := full.Body
	if full.Origin == "look" {
		text = lookPrompt(full.Body)
	}
	th, err := s.store.GetThread(ctx, runRow.UserID, runRow.ThreadID)
	if err != nil {
		return
	}
	s.runs.Start(runJob(runRow.UserID, runRow.ThreadID, runRow.AgentID, runRow.ID, full.ID, text, th.CastSessionID, s.priorTurns(ctx, runRow.UserID, runRow.ThreadID, full.ID)))
}

func (s *Server) settleRoutine(job run.Job, status string) {
	ctx := context.Background()
	runRow, err := s.store.GetRun(ctx, job.UserID, job.RunID)
	if err != nil || runRow.RoutineRunID == "" {
		return
	}
	rr, err := s.store.GetRoutineRun(ctx, job.UserID, runRow.RoutineRunID)
	if err != nil || rr.FinishedAt != "" {
		return
	}
	if status == "stopped" {
		_ = s.store.FinishRoutineRun(ctx, job.UserID, job.RunID, store.RoutineFailed, store.StoppedLine)
		s.notifyRoutineOutcome(ctx, job, rr, store.RoutineFailed, store.StoppedLine)
		return
	}
	if status == "failed" {
		_ = s.store.FinishRoutineRun(ctx, job.UserID, job.RunID, store.RoutineFailed, "The machine did not wake")
		s.notifyRoutineOutcome(ctx, job, rr, store.RoutineFailed, "The machine did not wake")
		return
	}
	if rows, err := s.store.ListRunApprovals(ctx, job.UserID, job.RunID); err == nil {
		for _, row := range rows {
			if row.Status != "expired" {
				continue
			}
			detail := row.Tool + " denied after " + strconv.Itoa(waitedMinutes(row)) + " min · finished without it"
			_ = s.store.FinishRoutineRun(ctx, job.UserID, job.RunID, store.RoutineExpired, detail)
			s.notifyRoutineOutcome(ctx, job, rr, store.RoutineExpired, detail)
			return
		}
	}
	dur := "0 s"
	if start, err := time.Parse(time.RFC3339, rr.StartedAt); err == nil {
		dur = formatSpan(s.store.Now().Sub(start))
	}
	detail := "Machine was running · " + dur
	if rr.PausedMS >= 0 {
		detail = "Woke the machine · " + dur
	}
	st := store.RoutineDone
	if rr.Status == store.RoutineLate || rr.Catchup {
		st = store.RoutineLate
		when := ""
		loc := time.UTC
		if routine, err := s.store.GetRoutine(ctx, job.UserID, rr.RoutineID); err == nil {
			if loaded, err := time.LoadLocation(routine.Timezone); err == nil {
				loc = loaded
			}
		}
		if start, err := time.Parse(time.RFC3339, rr.StartedAt); err == nil {
			when = start.In(loc).Format("3:04 PM")
		}
		detail = "castbot was offline · ran once at " + when
	}
	_ = s.store.FinishRoutineRun(ctx, job.UserID, job.RunID, st, detail)
	s.notifyRoutineOutcome(ctx, job, rr, st, detail)
}

func waitedMinutes(row store.Approval) int {
	created, err1 := time.Parse(time.RFC3339, row.CreatedAt)
	exp, err2 := time.Parse(time.RFC3339, row.ExpiresAt)
	if err1 != nil || err2 != nil {
		return 10
	}
	mins := int(exp.Sub(created).Round(time.Minute) / time.Minute)
	if mins < 1 {
		mins = 1
	}
	return mins
}

func (s *Server) denyRoutinePermission(job run.Job, appr store.Approval) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	runRow, err := s.store.GetRun(ctx, job.UserID, job.RunID)
	if err != nil || runRow.RoutineRunID == "" {
		return
	}
	rr, err := s.store.GetRoutineRun(ctx, job.UserID, runRow.RoutineRunID)
	if err != nil {
		return
	}
	routine, err := s.store.GetRoutine(ctx, job.UserID, rr.RoutineID)
	if err != nil || routine.ApprovalPolicy != store.ApprovalDeny {
		return
	}
	decided, ok, err := s.store.ClaimDecision(ctx, job.UserID, appr.ID, job.RunID, "denied", "routine")
	if err != nil || !ok {
		return
	}
	if user, err := s.store.GetUser(ctx, job.UserID); err == nil {
		_ = s.postPermission(ctx, user, runRow, decided.RequestID, false, false)
	}
	_ = s.store.ResumeAfterApproval(ctx, job.UserID, job.RunID)
	_ = s.store.MarkSent(ctx, job.UserID, appr.ID)
	s.runs.Hub.Notify(job.RunID)
}

func (s *Server) routinePreview(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if _, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id")); s.missing(w, err) {
		return
	}
	view := previewSchedule(r.URL.Query().Get("cron"), r.URL.Query().Get("tz"), s.store.Now())
	body, err := execTemplate("routinePreview", view)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(body))
}

func (s *Server) saveRoutine(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	in := store.RoutineInput{
		Name:           r.FormValue("name"),
		Cron:           r.FormValue("cron"),
		Timezone:       r.FormValue("tz"),
		Prompt:         r.FormValue("prompt"),
		MissedPolicy:   r.FormValue("missed"),
		ApprovalPolicy: r.FormValue("approval"),
		TriggerKind:    strings.TrimSpace(r.FormValue("trigger_kind")),
		Enabled:        true,
	}
	if in.TriggerKind == "" {
		in.TriggerKind = store.TriggerSchedule
	}
	if in.Timezone == "" && (in.TriggerKind == store.TriggerWebhook || in.TriggerKind == store.TriggerEmail) {
		in.Timezone = user.Timezone
	}
	if in.MissedPolicy == "" {
		in.MissedPolicy = store.MissedOnce
	}
	if in.ApprovalPolicy == "" {
		in.ApprovalPolicy = store.ApprovalWait
	}
	id := strings.TrimSpace(r.FormValue("id"))
	if msg := routineInputError(in); msg != "" {
		s.renderRoutineEditor(w, r, user, agent, id, in, msg, http.StatusBadRequest)
		return
	}
	var saved store.Routine
	if id == "" {
		saved, err = s.store.CreateRoutine(r.Context(), user.ID, agent.ID, in)
	} else {
		if cur, gerr := s.store.GetLiveRoutine(r.Context(), user.ID, id); gerr == nil {
			in.Enabled = cur.Enabled
		}
		saved, err = s.store.UpdateRoutine(r.Context(), user.ID, id, in)
	}
	if err == store.ErrInvalid {
		s.renderRoutineEditor(w, r, user, agent, id, in, cron.BadSchedule, http.StatusBadRequest)
		return
	}
	if s.missing(w, err) {
		return
	}
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if saved.TriggerKind == store.TriggerWebhook || saved.TriggerKind == store.TriggerBoth {
		if _, werr := s.store.GetRoutineWebhook(r.Context(), user.ID, saved.ID); errors.Is(werr, store.ErrNotFound) {
			if _, rawToken, cerr := s.store.CreateRoutineWebhook(r.Context(), user.ID, saved.ID); cerr == nil {
				s.renderRoutineDetailWithFlash(w, r, user, agent, saved.ID, webhookFlash{
					URL:  s.webhookURL(rawToken),
					Note: "Copy this webhook URL now. It is shown once.",
				}, http.StatusOK)
				return
			}
		}
	} else if id != "" {
		_ = s.store.RevokeRoutineWebhook(r.Context(), user.ID, saved.ID)
	}
	if saved.TriggerKind == store.TriggerEmail {
		if _, eerr := s.store.GetRoutineEmailTrigger(r.Context(), user.ID, saved.ID); errors.Is(eerr, store.ErrNotFound) {
			if _, rawToken, cerr := s.store.CreateRoutineEmailTrigger(r.Context(), user.ID, saved.ID); cerr == nil {
				s.renderRoutineDetailWithEmailFlash(w, r, user, agent, saved.ID, emailTriggerFlash{
					URL:  s.emailWebhookURL(rawToken),
					Note: "Copy this inbound email webhook URL now. Configure a sender allowlist or subject prefix below before sending emails.",
				}, http.StatusOK)
				return
			}
		}
	} else if id != "" {
		_ = s.store.RevokeRoutineEmailTrigger(r.Context(), user.ID, saved.ID)
	}
	http.Redirect(w, r, routineDetailPath(agent.ID, saved.ID), http.StatusSeeOther)
}

func (s *Server) renderRoutineEditor(w http.ResponseWriter, r *http.Request, user store.User, agent store.Agent, id string, in store.RoutineInput, msg string, status int) {
	q := r.URL.Query()
	if id == "" {
		q.Set("routine", "new")
	} else {
		q.Set("routine", id)
		q.Set("edit", "1")
	}
	q.Set("panel", "routines")
	r.URL.RawQuery = q.Encode()
	r.Form.Set("routine_error", msg)
	r.Form.Set("draft_name", in.Name)
	r.Form.Set("draft_cron", in.Cron)
	r.Form.Set("draft_tz", in.Timezone)
	r.Form.Set("draft_prompt", in.Prompt)
	r.Form.Set("draft_missed", in.MissedPolicy)
	r.Form.Set("draft_approval", in.ApprovalPolicy)
	r.Form.Set("draft_trigger", in.TriggerKind)
	s.renderAgent(w, r, user, agent.ID, false, "chat", status, "")
}

func routineInputError(in store.RoutineInput) string {
	if strings.TrimSpace(in.Name) == "" || len(strings.TrimSpace(in.Name)) > 80 {
		return "Name is required."
	}
	triggerKind := strings.TrimSpace(in.TriggerKind)
	if triggerKind == "" {
		triggerKind = store.TriggerSchedule
	}
	switch triggerKind {
	case store.TriggerSchedule, store.TriggerWebhook, store.TriggerBoth, store.TriggerEmail:
	default:
		return "Pick how this routine is triggered."
	}
	if triggerKind != store.TriggerWebhook && triggerKind != store.TriggerEmail {
		sched, err := cron.Parse(in.Cron)
		if err != nil {
			return cron.BadSchedule
		}
		loc, err := time.LoadLocation(strings.TrimSpace(in.Timezone))
		if err != nil {
			return "Pick a time zone."
		}
		if cron.TooFrequent(sched, loc) {
			return cron.TooClose
		}
	} else if tz := strings.TrimSpace(in.Timezone); tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			return "Pick a time zone."
		}
	}
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" || len(prompt) > 8000 {
		return "Say what the agent should do."
	}
	switch in.MissedPolicy {
	case store.MissedOnce, store.MissedSkip:
	default:
		return "Pick what happens when a run is missed."
	}
	switch in.ApprovalPolicy {
	case store.ApprovalWait, store.ApprovalDeny:
	default:
		return "Pick what happens when a step needs approval."
	}
	return ""
}

func (s *Server) toggleRoutine(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	on := r.FormValue("on") == "1"
	if _, err := s.store.SetRoutineEnabled(r.Context(), user.ID, r.PathValue("routine"), on); s.missing(w, err) {
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(agent.ID)+"?panel=routines", http.StatusSeeOther)
}

func (s *Server) runRoutine(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	row, err := s.store.ClaimManual(r.Context(), user.ID, r.PathValue("routine"))
	if err == store.ErrRoutineBusy || err == store.ErrProtected {
		http.Redirect(w, r, routineDetailPath(agent.ID, r.PathValue("routine")), http.StatusSeeOther)
		return
	}
	if s.missing(w, err) {
		return
	}
	if row.Launch {
		s.launchRoutine(r.Context(), row)
		fresh, ferr := s.store.GetRoutineRun(r.Context(), user.ID, row.ID)
		if ferr == nil && fresh.ThreadID != "" {
			http.Redirect(w, r, "/agents/"+url.PathEscape(agent.ID)+"?thread="+url.QueryEscape(fresh.ThreadID), http.StatusSeeOther)
			return
		}
	}
	http.Redirect(w, r, routineDetailPath(agent.ID, row.RoutineID), http.StatusSeeOther)
}

func (s *Server) deleteRoutine(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	if err := s.store.DeleteRoutine(r.Context(), user.ID, r.PathValue("routine")); s.missing(w, err) {
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(agent.ID)+"?panel=routines", http.StatusSeeOther)
}

func routineDetailPath(agentID, routineID string) string {
	return "/agents/" + url.PathEscape(agentID) + "?panel=routines&routine=" + url.QueryEscape(routineID)
}
