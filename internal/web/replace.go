package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/replace"
	"github.com/scott/castbot/internal/store"
)

const replaceSentence = "This machine is being replaced."

type replaceStep struct {
	Title, Detail string
	Done, Now     bool
}

type histItem struct {
	When, Text string
}

type replaceView struct {
	ImageTag, ImageLine                         string
	Update, Same, HasImage                      bool
	HintBold, HintRest                          string
	Reason, ReasonHref, ReasonLabel, Opener     string
	Lock, LockLine, Already                     bool
	Steps                                       []replaceStep
	Fine                                        string
	Banner, BannerBold, BannerRest, BannerExtra string
	BannerWarn                                  string
	TryAgain                                    bool
	CanReplace, ShowButton                      bool
	Confirm, PausedNote                         bool
	CanRollback, RollbackConfirm                bool
	RollbackTag                                 string
	RollbackDays                                int
	NowTag, NextTag                             string
	ChatBold, ChatRest                          string
	History                                     []histItem
	HistoryMore                                 bool
	HistoryNext                                 int
	NoMachine                                   bool
	LogNote                                     string
	Poll                                        bool
	Upgrades                                    []sizeOffer
	UpgradeConfirm                              bool
	UpgradeSize, UpgradeLabel                   string
}

type sizeOffer struct {
	Value, Title, Detail string
}

func (s *Server) attachReplace(ctx context.Context, user store.User, agent store.Agent, vm machineView, p *page) {
	view := s.replaceView(ctx, user, agent, vm, false)
	p.Replace = view
	if view.Lock {
		markReplacing(p, agent.ID)
	}
}

func markReplacing(p *page, id string) {
	title := p.Agent.Title
	if title == "" {
		title = p.Agent.Name
	}
	sub := title + " · Replacing machine"
	p.Agent.Dot = "start"
	p.Agent.ChipClass = "start"
	p.Agent.ChipLabel = "Replacing"
	p.Agent.ChipMeta = ""
	p.Agent.Sub = sub
	for i := range p.Sections {
		for j := range p.Sections[i].Agents {
			if p.Sections[i].Agents[j].ID == id {
				p.Sections[i].Agents[j].Dot = "start"
				p.Sections[i].Agents[j].Sub = sub
				p.Sections[i].Agents[j].SubClass = ""
			}
		}
	}
}

func (s *Server) replaceView(ctx context.Context, user store.User, agent store.Agent, vm machineView, confirm bool) replaceView {
	loc := userLocation(user.Timezone)
	live, err := s.store.LiveVM(ctx, user.ID, agent.ID)
	has := err == nil
	var vmPtr *store.VM
	if has {
		vmPtr = &live
	}
	kind := s.agentHostKind(agent, vmPtr)
	meta := s.hostMetaFor(kind)
	_, image, _ := s.hostConfigFor(kind)
	next := replace.ImageTag(image)
	var out replaceView
	out.NextTag = next
	if has && live.Image != "" {
		out.HasImage = true
		out.NowTag = replace.ImageTag(live.Image)
		out.ImageTag = out.NowTag
		if next != "" && out.NowTag != next {
			out.Update = true
			out.ImageLine = out.NowTag + " · Update available"
			out.HintBold = "A newer runtime is available (" + next + ")."
			out.HintRest = "Replace machine moves " + agent.Name + " onto it and keeps the agent, its chats and its memory."
		} else if next != "" {
			out.Same = true
			out.ImageLine = out.NowTag
			out.HintBold = agent.Name + " is on the current runtime (" + next + ")."
			out.HintRest = "You can still replace the machine if it misbehaves; the agent is kept."
		}
	}
	row, rowErr := s.store.LatestReplacement(ctx, user.ID, agent.ID)
	running := rowErr == nil && row.State == "running"
	if !has && image != "" && vm.CanStart && !vm.CanRetry {
		out.NoMachine = true
		out.ShowButton = false
	}
	if has && image != "" && (live.State == "running" || live.State == "paused" || live.State == "creating" || live.State == "failed") {
		out.ShowButton = true
	}
	if running {
		out.HintBold, out.HintRest = "", ""
		out = s.progressView(out, row, user, loc)
		out.Lock = true
		out.CanReplace = false
		out.ShowButton = true
		out.Poll = true
		if strings.HasPrefix(row.Actor, "cli") {
			out.Already = true
			out.Reason = "A replacement is already running."
		} else {
			out.LockLine = true
		}
		n, title, _ := replace.UIStep(row.Step)
		out.ChatBold = "Replacing the machine: " + strings.ToLower(title) + "."
		out.ChatRest = fmt.Sprintf("Step %d of 4. Your chats are safe.", n)
	} else if rowErr == nil && s.store.ReplacementAge(row.CreatedAt) < 24*time.Hour && row.FinishedAt != "" && s.store.ReplacementAge(row.FinishedAt) < 24*time.Hour {
		out = s.resultView(ctx, out, row, user.ID, agent)
	}
	if !running && has && image != "" {
		_, line, err := s.store.ReplacePrecheck(ctx, user.ID, agent.ID)
		if err == nil && line != "" && line != "This agent has no machine yet." {
			out.Reason = line
			out.CanReplace = false
			switch line {
			case "Finish or stop the reply in progress first.":
				out.ReasonHref = "/agents/" + url.PathEscape(agent.ID)
				out.ReasonLabel = "Go to chat"
			case "Answer the waiting approval first.":
				out.ReasonHref = "/agents/" + url.PathEscape(agent.ID) + "?panel=approvals"
				out.ReasonLabel = "Review approval"
			}
		} else if err == nil && line == "" {
			out.CanReplace = true
		}
	}
	if confirm && out.CanReplace {
		out.Confirm = true
		out.PausedNote = has && live.State == "paused"
	}
	if out.CanReplace && !meta.CanResizeInPlace {
		out.Upgrades = upgradeOffers(agent.Size)
	}
	if size, _ := ctx.Value(resizeKey{}).(string); size != "" && out.CanReplace && !meta.CanResizeInPlace && host.Larger(agent.Size, size) {
		out.UpgradeConfirm = true
		out.UpgradeSize = size
		out.UpgradeLabel = sizeLabel(size)
		out.PausedNote = has && live.State == "paused"
	}
	if !out.Lock && out.HasImage {
		if rb, err := s.store.ActiveRollback(ctx, user.ID, agent.ID); err == nil {
			tag := replace.ImageTag(rb.Image)
			if tag != "" && tag != out.NowTag {
				out.RollbackTag = tag
				out.RollbackDays = int(store.RollbackWindow / (24 * time.Hour))
				out.CanRollback = out.CanReplace
			}
		}
	}
	shown, more, nextOff := pageHistory(s.replaceHistory(ctx, user, agent.ID, loc), 0)
	out.History = shown
	out.HistoryMore = more
	out.HistoryNext = nextOff
	if out.Banner == "ok" {
		out.LogNote = "Machine logs from the new machine. Logs from the old machine were not kept."
	}
	return out
}

func (s *Server) progressView(out replaceView, row store.Replacement, user store.User, loc *time.Location) replaceView {
	n, _, _ := replace.UIStep(row.Step)
	titles := []string{"Starting a new machine", "Copying memory and files", "Switching over", "Removing the old machine"}
	for i, title := range titles {
		step := replaceStep{Title: title, Done: i+1 < n, Now: i+1 == n}
		if step.Now && i == 0 {
			step.Detail = "Waiting for the new machine to be ready · up to 4 min"
		}
		if step.Now && i == 1 && (row.MemoryBytes > 0 || row.FilesTotal > 0) {
			var parts []string
			if row.Woke {
				parts = append(parts, "Woke the old machine")
			}
			parts = append(parts, "memory "+formatBytes(row.MemoryBytes))
			parts = append(parts, fmt.Sprintf("%d of %d files", row.FilesDone, row.FilesTotal))
			step.Detail = strings.Join(parts, " · ")
		}
		out.Steps = append(out.Steps, step)
	}
	when := clock(row.CreatedAt, loc)
	if strings.HasPrefix(row.Actor, "web:") {
		out.Fine = "This panel updates on its own every 2 s and keeps going if you close the page. Started " + when + " by " + strings.TrimPrefix(row.Actor, "web:") + "."
	} else {
		out.Fine = "Started " + when + " from the admin CLI on the host. This panel updates on its own every 2 s."
	}
	return out
}

func copiedFiles(n int) string {
	if n == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}

func (s *Server) resultView(ctx context.Context, out replaceView, row store.Replacement, userID string, agent store.Agent) replaceView {
	if row.State == "succeeded" {
		out.Banner = "ok"
		out.BannerBold = "Machine replaced."
		rest := "Now on " + replace.ImageTag(row.NewImage) + "."
		if !row.NoCopy {
			rest = "Now on " + replace.ImageTag(row.NewImage) + ". Copied memory and " + copiedFiles(row.FilesTotal) + "."
		}
		out.BannerRest = rest
		if s.hasActiveCLI(ctx, userID, agent.ID) {
			out.BannerExtra = "Run Add to Cast CLI again to reconnect the Cast CLI."
		}
		if row.DeletePending {
			out.BannerWarn = "The old machine is not deleted yet. castbot will keep trying."
		}
		out.NowTag = replace.ImageTag(row.NewImage)
		out.ImageTag = out.NowTag
		if out.NextTag != "" && out.NowTag != out.NextTag {
			out.Update = true
			out.Same = false
			out.ImageLine = out.NowTag + " · Update available"
			out.HintBold = "A newer runtime is available (" + out.NextTag + ")."
			out.HintRest = "Replace machine moves " + agent.Name + " onto it and keeps the agent, its chats and its memory."
		} else if out.NextTag != "" {
			out.Update = false
			out.Same = true
			out.ImageLine = out.NowTag
			out.HintBold = agent.Name + " is on the current runtime (" + out.NextTag + ")."
			out.HintRest = "You can still replace the machine if it misbehaves; the agent is kept."
		}
		return out
	}
	if row.State == "failed" {
		out.Banner = "err"
		out.BannerBold = "The machine was not replaced."
		out.BannerRest = "Your agent is still on the old machine (" + replace.ImageTag(row.OldImage) + ") and nothing was lost."
		out.BannerExtra = replace.Reason(row.Class)
		if row.Detail != "" {
			out.BannerExtra = row.Detail
		}
		out.BannerWarn = "Next: try again in a few minutes. " + agent.Name + " keeps working on the old machine in the meantime. If it keeps failing, ask your castbot admin."
		out.TryAgain = true
	}
	return out
}

func (s *Server) hasActiveCLI(ctx context.Context, userID, agentID string) bool {
	tokens, err := s.store.ListCLITokens(ctx, userID, agentID)
	if err != nil {
		return false
	}
	for _, tok := range tokens {
		if tok.RevokedAt == "" {
			return true
		}
	}
	return false
}

const machineHistoryPage = 5

// pageHistory returns one page of history, newest first.
// offset is how many rows are already on the page.
func pageHistory(items []histItem, offset int) (shown []histItem, more bool, next int) {
	if offset < 0 {
		offset = 0
	}
	if offset > len(items) {
		offset = len(items)
	}
	end := offset + machineHistoryPage
	if end > len(items) {
		end = len(items)
	}
	return items[offset:end], end < len(items), end
}

func (s *Server) replaceHistory(ctx context.Context, user store.User, agentID string, loc *time.Location) []histItem {
	events, err := s.store.ListVMEvents(ctx, user.ID, agentID)
	if err != nil || len(events) == 0 {
		return nil
	}
	actor, class := "", ""
	cleanup := false
	if row, err := s.store.LatestReplacement(ctx, user.ID, agentID); err == nil {
		actor, class = row.Actor, row.Class
		cleanup = row.CleanupPending
	}
	var out []histItem
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if ev.Kind == store.EventReplaceNoCopy {
			continue
		}
		text := historyLabel(ev.Kind)
		if ev.Kind == store.EventReplaceRequest {
			if strings.HasPrefix(actor, "web:") {
				text = "Replace requested by " + strings.TrimPrefix(actor, "web:")
			} else if strings.HasPrefix(actor, "cli") || actor == "cli" {
				text = "Replace requested from the admin CLI"
			}
		}
		if ev.Kind == store.EventReplaceFailed && class != "" {
			text = "Replace failed at " + class + ", new machine deleted"
			if cleanup {
				text = "Replace failed at " + class
			}
		}
		if text == "" {
			continue
		}
		out = append(out, histItem{When: historyWhen(ev.At, loc), Text: text})
	}
	return out
}

func historyLabel(kind string) string {
	switch kind {
	case store.EventReplaceRequest:
		return "Replace requested"
	case store.EventReplaceSwitch:
		return "Switched to the new machine"
	case store.EventReplaceFailed:
		return "Replace failed, new machine deleted"
	case store.EventReplaceDelete:
		return "Old machine delete still pending"
	case store.EventWakeRequested, store.EventWakeRunning:
		return "Woke for a message"
	case store.EventPauseRequested, store.EventPauseObserved:
		return "Paused after idle"
	case store.EventRunning:
		return "Machine running"
	case store.EventCreateRequested, store.EventCreateAccepted:
		return "Machine create requested"
	case store.EventDelete:
		return "Machine deleted"
	case store.EventGuestReady:
		return "Guest ready"
	default:
		return ""
	}
}

func historyWhen(stamp string, loc *time.Location) string {
	t, ok := inZone(stamp, loc)
	if !ok {
		return stamp
	}
	now := time.Now()
	if loc != nil {
		now = now.In(loc)
	}
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return "Today " + t.Format("3:04 PM")
	}
	return t.Format("Jan 2, 3:04 PM")
}

func clock(stamp string, loc *time.Location) string {
	t, ok := inZone(stamp, loc)
	if !ok {
		return stamp
	}
	return t.Format("3:04 PM")
}

func formatBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1024*1024 {
		return trimFloat(float64(n)/1024) + " KB"
	}
	return trimFloat(float64(n)/(1024*1024)) + " MB"
}

func trimFloat(v float64) string {
	s := fmt.Sprintf("%.1f", v)
	return strings.TrimSuffix(s, ".0")
}

func (s *Server) confirmReplace(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	r = r.WithContext(context.WithValue(r.Context(), confirmKey{}, true))
	s.renderChat(w, r, user, r.PathValue("id"), false, "machine", http.StatusOK, "")
}

func (s *Server) machineCard(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	agent, err := s.store.GetAgent(r.Context(), user.ID, id)
	if s.missing(w, err) {
		return
	}
	// A finished replace has to reload the whole page. The poll only swaps
	// the progress block, so the chip and the sidebar would stay on Replacing.
	if !s.replacing(r.Context(), user.ID, id) {
		w.Header().Set("HX-Redirect", "/agents/"+url.PathEscape(id)+"/machine")
		w.WriteHeader(http.StatusOK)
		return
	}
	row, err := s.store.LatestReplacement(r.Context(), user.ID, agent.ID)
	if err != nil || row.State != "running" {
		w.Header().Set("HX-Redirect", "/agents/"+url.PathEscape(id)+"/machine")
		w.WriteHeader(http.StatusOK)
		return
	}
	out := s.progressView(replaceView{}, row, user, userLocation(user.Timezone))
	s.render(w, http.StatusOK, "replaceProgress", page{
		Agent:   agentView{ID: agent.ID, Name: agent.Name},
		Replace: out,
	})
}

func (s *Server) postReplace(w http.ResponseWriter, r *http.Request) {
	s.launchReplace(w, r, "")
}

func (s *Server) confirmResize(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	size := r.URL.Query().Get("size")
	if !host.Larger(agent.Size, size) {
		writeText(w, http.StatusBadRequest, "Bad request\n")
		return
	}
	ctx := context.WithValue(r.Context(), resizeKey{}, size)
	s.renderChat(w, r.WithContext(ctx), user, agent.ID, false, "machine", http.StatusOK, "")
}

func (s *Server) postResize(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	var vmPtr *store.VM
	if vm, verr := s.store.LiveVM(r.Context(), user.ID, agent.ID); verr == nil {
		vmPtr = &vm
	}
	if s.hostMetaFor(s.agentHostKind(agent, vmPtr)).CanResizeInPlace {
		s.postDockerResize(w, r)
		return
	}
	s.launchReplace(w, r, r.FormValue("size"))
}

func (s *Server) postDockerResize(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	vm, vmErr := s.store.LiveVM(r.Context(), user.ID, agent.ID)
	var vmPtr *store.VM
	if vmErr == nil {
		vmPtr = &vm
	}
	kind := s.agentHostKind(agent, vmPtr)
	meta := s.hostMetaFor(kind)
	nextSize, cpu, memMiB, errMsg := parseFlexResourceForm(r.FormValue("cpu"), r.FormValue("memory_gib"), r.FormValue("size"), meta)
	if errMsg != "" {
		s.renderChat(w, r, user, agent.ID, false, "machine", http.StatusBadRequest, errMsg)
		return
	}
	if errors.Is(vmErr, store.ErrNotFound) || vm.MicroVMID == "" || vm.MicroVMID == "pending" {
		if err := s.store.SetAgentSize(r.Context(), user.ID, agent.ID, nextSize); err != nil {
			if s.missing(w, err) {
				return
			}
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/agents/"+url.PathEscape(agent.ID)+"?panel=machine", http.StatusSeeOther)
		return
	}
	if vmErr != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if s.replacing(r.Context(), user.ID, agent.ID) {
		s.renderChat(w, r, user, agent.ID, false, "machine", http.StatusConflict, "A replacement is already running.")
		return
	}
	_, line, err := s.store.ReplacePrecheck(r.Context(), user.ID, agent.ID)
	if err != nil {
		if s.missing(w, err) {
			return
		}
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if line != "" {
		s.renderChat(w, r, user, agent.ID, false, "machine", http.StatusConflict, line)
		return
	}
	h, _, _ := s.hostConfigForVM(agent, vm)
	resizer, ok := h.(host.Resizer)
	if !ok {
		s.renderChat(w, r, user, agent.ID, false, "machine", http.StatusBadRequest, "This machine host does not support in-place resize.")
		return
	}
	rctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	resized, rerr := resizer.Resize(rctx, vm.MicroVMID, cpu, memMiB)
	cancel()
	if rerr != nil {
		s.renderChat(w, r, user, agent.ID, false, "machine", http.StatusBadGateway, "Could not update container resource limits.")
		return
	}
	if err := s.store.FinishVM(r.Context(), user.ID, agent.ID, resized.ID, resized.Endpoint, resized.State, ""); err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if err := s.store.SetAgentSize(r.Context(), user.ID, agent.ID, nextSize); err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if resized.State == "running" {
		if endpoint, token, cerr := s.store.VMCredentials(r.Context(), user.ID, agent.ID); cerr == nil && endpoint != "" && token != "" {
			if freshVM, verr := s.store.LiveVM(r.Context(), user.ID, agent.ID); verr == nil {
				s.prov.Add(1)
				go func() {
					defer s.prov.Done()
					pctx, pcancel := context.WithTimeout(context.Background(), 30*time.Second)
					s.probeGuest(pctx, h, user.ID, agent.ID, freshVM, endpoint, token, time.Now())
					pcancel()
				}()
			}
		}
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(agent.ID)+"?panel=machine", http.StatusSeeOther)
}

func (s *Server) launchReplace(w http.ResponseWriter, r *http.Request, upgrade string) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	if upgrade != "" && !host.Larger(agent.Size, upgrade) {
		writeText(w, http.StatusBadRequest, "Bad request\n")
		return
	}
	if s.replacing(r.Context(), user.ID, agent.ID) {
		writeText(w, http.StatusConflict, "A replacement is already running.\n")
		return
	}
	vm, line, err := s.store.ReplacePrecheck(r.Context(), user.ID, agent.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeText(w, http.StatusNotFound, "Not found\n")
			return
		}
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if line != "" {
		writeText(w, http.StatusConflict, line+"\n")
		return
	}
	h, image, publicURL := s.hostConfigForVM(agent, vm)
	if h == nil || image == "" || publicURL == "" {
		writeText(w, http.StatusBadRequest, "No machine host is configured.\n")
		return
	}
	s.prov.Add(1)
	go func() {
		defer s.prov.Done()
		ctx, cancel := context.WithTimeout(context.Background(), replace.RunLimit)
		defer cancel()
		_, err := replace.Run(ctx, s.store, h, replace.Options{
			UserID: user.ID, AgentID: agent.ID,
			ActorKind: "user", ActorID: user.ID, Actor: "web:" + user.Email,
			Image: image, PublicURL: publicURL, DataDir: s.dataDir,
			UpgradeSize: upgrade,
		})
		if err != nil {
			log.Printf("replace finished agent %s class %s", agent.ID, replaceClass(err))
		}
		if !s.replacing(ctx, user.ID, agent.ID) {
			s.maybeGreet(ctx, user.ID, agent.ID)
			s.fireAfterRun(ctx, user.ID, agent.ID)
		}
	}()
	target := "/agents/" + url.PathEscape(agent.ID) + "/machine"
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func replaceClass(err error) string {
	var kept *replace.Kept
	if errors.As(err, &kept) {
		return kept.Error()
	}
	var human *replace.NeedsHuman
	if errors.As(err, &human) {
		return "delete pending"
	}
	return "error"
}

func (s *Server) replacing(ctx context.Context, userID, agentID string) bool {
	_, err := s.store.ActiveReplacement(ctx, userID, agentID)
	return err == nil
}

func (s *Server) refuseReplacing(w http.ResponseWriter, r *http.Request, userID, agentID string) bool {
	if !s.replacing(r.Context(), userID, agentID) {
		return false
	}
	writeText(w, http.StatusConflict, replaceSentence+"\n")
	return true
}

// SetDataDir is the directory for replace temp files. It is the database directory.
func (s *Server) SetDataDir(dir string) {
	s.mu.Lock()
	s.dataDir = strings.TrimSpace(dir)
	s.mu.Unlock()
}

func (s *Server) resolveReplaceHost(ctx context.Context, userID, agentID string) host.AgentHost {
	h, _, _ := s.hostConfigForAgentID(ctx, userID, agentID)
	return h
}

// RecoverReplacements finishes or rolls back replaces that have gone stale.
// A replace that is still heartbeating is left for its owner.
func (s *Server) RecoverReplacements(ctx context.Context) {
	if !s.hasAnyHost() {
		return
	}
	if err := replace.RecoverStaleWith(ctx, s.store, s.resolveReplaceHost, replace.StaleAfter); err != nil {
		log.Printf("replace recovery failed")
	}
}

// RetryReplaceDeletes keeps trying to delete an old machine after the switch.
func (s *Server) RetryReplaceDeletes(ctx context.Context) {
	delay := 2 * time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if s.hasAnyHost() {
			cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			_ = replace.RetryDeletesWith(cctx, s.store, s.resolveReplaceHost)
			_ = replace.RecoverStaleWith(cctx, s.store, s.resolveReplaceHost, replace.StaleAfter)
			cancel()
		}
		if delay < 60*time.Second {
			delay *= 2
			if delay > 60*time.Second {
				delay = 60 * time.Second
			}
		}
	}
}

type confirmKey struct{}

func wantsConfirm(r *http.Request) bool {
	v, _ := r.Context().Value(confirmKey{}).(bool)
	return v
}

type resizeKey struct{}

func resizeTarget(r *http.Request) string {
	size, _ := r.Context().Value(resizeKey{}).(string)
	return size
}

func upgradeOffers(current string) []sizeOffer {
	var out []sizeOffer
	if host.Larger(current, host.MediumSize) {
		out = append(out, sizeOffer{
			Value:  host.MediumSize,
			Title:  "Upgrade to Medium",
			Detail: "2 vCPU / 4 GiB. Includes a lightweight browser session. Starts a new machine at this size and copies memory and workspace files.",
		})
	}
	if host.Larger(current, host.LargeSize) {
		out = append(out, sizeOffer{
			Value:  host.LargeSize,
			Title:  "Upgrade to Large",
			Detail: "8 vCPU / 16 GiB. Starts a new machine at this size and copies memory and workspace files. Full desktop computer is on a large machine.",
		})
	}
	return out
}
