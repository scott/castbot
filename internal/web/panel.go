package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/scott/castbot/internal/castcfg"
	"github.com/scott/castbot/internal/store"
)

// approvalHistoryPage is how many Earlier cards show before Show more.
const approvalHistoryPage = 8

const toastCookie = "castbot_toasted"

// glanceRow is one "At a glance" link on the Agent tab.
type glanceRow struct {
	Title, Sub, Href string
}

// toastView is one approval toast for an agent the person is not viewing.
type toastView struct {
	AgentName, Tool, Href string
}

func requestedPanel(r *http.Request) string {
	switch r.URL.Query().Get("panel") {
	case "agent", "machine", "secrets", "approvals", "routines", "files", "memory", "computer":
		return r.URL.Query().Get("panel")
	}
	if r.URL.Query().Get("pane") == "1" {
		return "agent"
	}
	return ""
}

func panelPartial(r *http.Request) bool {
	if r.Header.Get("HX-Request") != "true" {
		return false
	}
	switch r.Header.Get("HX-Target") {
	case "agent-panel", "#agent-panel":
		return true
	default:
		return false
	}
}

// switchPartial is the chat column and the open panel, without the sidebar.
// A sidebar click uses it so the document does not reload.
func switchPartial(r *http.Request) bool {
	if r.Header.Get("HX-Request") != "true" {
		return false
	}
	switch r.Header.Get("HX-Target") {
	case "stage", "#stage":
		return true
	default:
		return false
	}
}

// outsidePanelChrome is true when this response also paints a drawer or modal
// that lives outside #agent-panel. A panel swap cannot show that chrome.
func outsidePanelChrome(p page) bool {
	return p.Vault.Drawer || p.Vault.ModalOpen || p.Routines.Delete.On || p.Replace.Confirm || p.Replace.RollbackConfirm
}

func panelRedirect(r *http.Request) string {
	if r.URL.RequestURI() != "" {
		return r.URL.RequestURI()
	}
	loc := r.URL.Path
	if r.URL.RawQuery != "" {
		loc += "?" + r.URL.RawQuery
	}
	return loc
}

func panelTemplate(p page) string {
	switch p.Panel {
	case "files":
		return "filesPane"
	case "memory":
		return "memoryPane"
	case "routines":
		return "routinesPane"
	case "secrets":
		return "secretPanel"
	case "machine":
		return "machinePane"
	case "computer":
		return "computerPane"
	case "approvals":
		return "approvalsPane"
	default:
		return "agentPane"
	}
}

func (s *Server) redirectLegacy(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if r.URL.Path == "/usage" {
		http.Redirect(w, r, "/settings#usage", http.StatusFound)
		return
	}
	panel := "approvals"
	switch r.URL.Path {
	case "/routines":
		panel = "routines"
	case "/files":
		panel = "files"
	}
	agents, err := s.store.ListAgents(r.Context(), user.ID)
	if err != nil || len(agents) == 0 {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	id := mostRecentAgent(agents).ID
	if panel == "approvals" {
		if rows, err := s.store.ListPendingApprovals(r.Context(), user.ID); err == nil && len(rows) > 0 {
			id = rows[0].AgentID
		}
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(id)+"?panel="+panel, http.StatusFound)
}

func (s *Server) redirectAgentPanel(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	panel := "machine"
	switch {
	case strings.HasSuffix(r.URL.Path, "/routines"):
		panel = "routines"
	case strings.HasSuffix(r.URL.Path, "/files"):
		panel = "files"
	case strings.HasSuffix(r.URL.Path, "/memory"):
		panel = "memory"
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(agent.ID)+"?panel="+panel, http.StatusFound)
}

func mostRecentAgent(agents []store.Agent) store.Agent {
	best := agents[0]
	for _, a := range agents[1:] {
		if a.CreatedAt > best.CreatedAt || (a.CreatedAt == best.CreatedAt && a.ID > best.ID) {
			best = a
		}
	}
	return best
}

func (s *Server) applyPanel(w http.ResponseWriter, r *http.Request, user store.User, agent store.Agent, p *page) bool {
	panel := requestedPanel(r)
	if wantsConfirm(r) || wantsRollback(r) || resizeTarget(r) != "" {
		panel = "machine"
	}
	p.Computer = s.supportsBrowserFor(agent.HostKind, agent.Size)
	p.BrowserOnly = s.isBrowserOnlyFor(agent.HostKind, agent.Size)
	if p.BrowserOnly {
		p.ComputerLabel = "Browser"
	} else if p.Computer {
		p.ComputerLabel = "Computer"
	}
	if p.Computer {
		p.VisionSnapshots, _ = s.store.AgentVisionSnapshots(r.Context(), user.ID, agent.ID)
	}
	if panel == "computer" && !p.Computer {
		panel = "machine"
	}
	if p.Panel == "files" {
		panel = "files"
	}
	if panel == "" && p.Vault.Panel {
		panel = "secrets"
	}
	if panel == "" && p.Routines.On {
		panel = "routines"
	}
	if panel != "" {
		p.Panel = panel
		p.Pane = true
		switch r.URL.Query().Get("desk") {
		case "yours", "back", "closed":
			p.Desk = r.URL.Query().Get("desk")
		}
		if !strings.HasSuffix(r.URL.Path, "/machine/card") {
			p.Page = "chat"
			p.Tab = "chat"
		}
	}
	switch panel {
	case "agent":
		s.fillGlance(r, user, agent, p)
		s.fillAgentPages(r, user, agent, p)
		s.fillSharePeople(r, user, agent, p)
	case "approvals":
		s.fillApprovals(r, user, agent, p)
	case "memory":
		s.fillMemory(r, user, agent, p)
	case "secrets":
		if !p.Vault.Panel {
			p.Vault.Panel = true
			if err := s.fillAgentSecrets(r, user, agent, p); err != nil {
				if !s.missing(w, err) {
					http.Error(w, "Error", http.StatusInternalServerError)
				}
				return false
			}
		}
	}
	if p.HasAgent {
		p.OtherApprovals = p.Approvals - p.Agent.Approvals
		if p.OtherApprovals < 0 {
			p.OtherApprovals = 0
		}
	}
	if op := r.URL.Query().Get("opener"); op == "replace-open" || op == "replace-hint" || op == "rollback-open" {
		p.Replace.Opener = op
	}
	restoreNeeds(p)
	return true
}

func restoreNeeds(p *page) {
	fix := func(a *agentView) {
		// A shared card keeps the label fillSidebar set. The owner's
		// approval count is not this person's work.
		if a.Shared {
			return
		}
		if a.Approvals > 0 {
			a.Sub = joinDot(a.Title, "needs you")
			a.SubClass = ""
		}
	}
	fix(&p.Agent)
	for i := range p.Sections {
		for j := range p.Sections[i].Agents {
			fix(&p.Sections[i].Agents[j])
		}
	}
}

func (s *Server) fillSharePeople(r *http.Request, user store.User, agent store.Agent, p *page) {
	people, err := s.store.ListMembers(r.Context(), user.ID)
	if err != nil {
		return
	}
	shares, err := s.store.ListShares(r.Context(), user.ID, agent.ID)
	if err != nil {
		return
	}
	on := map[string]bool{}
	for _, row := range shares {
		on[row.MemberID] = true
	}
	var members []memberView
	for _, person := range people {
		if person.ID == user.ID {
			continue
		}
		members = append(members, memberView{
			ID: person.ID, Name: person.DisplayName, Email: person.Email,
			Checked: on[person.ID],
		})
	}
	p.Members = members
}

func (s *Server) fillGlance(r *http.Request, user store.User, agent store.Agent, p *page) {
	loc := userLocation(user.Timezone)
	now := s.store.Now()
	base := "/agents/" + url.PathEscape(agent.ID)
	p.ModelTitle, p.ModelSub = s.modelLine(r, user.ID, agent.Model)
	chain := s.store.EffectiveModelChain(r.Context(), user.ID, agent)
	if len(chain) > 1 {
		p.ModelFallbacks = formatFallbackSummary(chain[1:])
	}
	s.fillAgentBudget(r.Context(), user, agent, p)
	machineSub := p.Agent.ChipLabel
	if machineSub == "" {
		machineSub = "No machine"
	}
	if p.Replace.Update {
		machineSub += " · update available"
	}
	rows := []glanceRow{{
		Title: "Machine", Sub: machineSub, Href: base + "?panel=machine",
	}}
	if agent.Approvals > 0 {
		title := "1 approval waiting"
		if agent.Approvals != 1 {
			title = fmt.Sprintf("%d approvals waiting", agent.Approvals)
		}
		sub := "Open"
		if list, err := s.store.ListAgentApprovals(r.Context(), user.ID, agent.ID); err == nil {
			var pending []store.Approval
			for _, row := range list {
				if row.Status == "pending" && row.Origin == "web" {
					pending = append(pending, row)
				}
			}
			if len(pending) > 0 {
				tool := pending[0].Tool
				if tool == "" {
					tool = "a tool"
				}
				sub = tool
				if age := relAge(pending[0].CreatedAt, now); age != "" {
					sub += " · " + age
				}
				if len(pending) > 1 {
					sub = fmt.Sprintf("%s and %d more", tool, len(pending)-1)
				}
			}
		}
		rows = append(rows, glanceRow{Title: title, Sub: sub, Href: base + "?panel=approvals"})
	} else {
		rows = append(rows, glanceRow{Title: "Approvals", Sub: "Nothing waiting", Href: base + "?panel=approvals"})
	}
	secretTitle, secretSub := s.secretGlance(r, user.ID, agent)
	rows = append(rows, glanceRow{Title: secretTitle, Sub: secretSub, Href: base + "?panel=secrets"})
	routineTitle, routineSub := s.routineGlance(r, user, agent, now, loc)
	rows = append(rows, glanceRow{Title: routineTitle, Sub: routineSub, Href: base + "?panel=routines"})
	fileTitle, fileSub := s.fileGlance(r, user, agent, loc)
	rows = append(rows, glanceRow{Title: fileTitle, Sub: fileSub, Href: base + "?panel=files"})
	memSub := "Notes, search, shared knowledge"
	if knotes, err := s.store.ListWorkspaceKnowledge(r.Context(), user.ID); err == nil && len(knotes) > 0 {
		if len(knotes) == 1 {
			memSub = "1 shared knowledge note"
		} else {
			memSub = fmt.Sprintf("%d shared knowledge notes", len(knotes))
		}
	}
	rows = append(rows, glanceRow{Title: "Memory", Sub: memSub, Href: base + "?panel=memory"})
	if p.Computer {
		if p.BrowserOnly {
			rows = append(rows, glanceRow{Title: "Browser", Sub: "Open the live browser", Href: base + "?panel=computer"})
		} else {
			rows = append(rows, glanceRow{Title: "Computer", Sub: "Open the screen", Href: base + "?panel=computer"})
		}
	}
	p.Glance = rows
}

func (s *Server) modelLine(r *http.Request, userID, model string) (string, string) {
	if strings.TrimSpace(model) == "" {
		return "No model saved", "Keys stay on your account."
	}
	sub := "Keys stay on your account."
	if inf, ok := castcfg.InferenceFor(model); ok && inf.Keyless && inf.Key == "ollama" {
		if s.ollamaReady() {
			sub = "Local Ollama (no key needed)"
		} else {
			sub = "Local Ollama is not configured on this server."
		}
	} else if slot, ok := slotForModel(model); ok {
		label, value, shared := s.accountVault(r.Context(), userID, []string{slot.ID, slot.Manifest})
		if value != "" && shared {
			sub = "Account key, shared by this workspace."
		} else if value != "" && label != "" {
			sub = "From your vault · " + label
		} else if strings.TrimSpace(providerEnv(slot.Manifest)) != "" {
			sub = serverKeyLabel
		}
	}
	return modelLabel(model), sub
}

func (s *Server) secretGlance(r *http.Request, userID string, agent store.Agent) (string, string) {
	n := 0
	var names []string
	server := false
	if rows, err := s.store.GrantedMeta(r.Context(), userID, agent.ID); err == nil {
		for _, row := range rows {
			n++
			if row.Name != "" {
				names = append(names, row.Name)
			}
		}
	}
	if slot, ok := slotForModel(agent.Model); ok {
		label, value, _ := s.accountVault(r.Context(), userID, []string{slot.ID, slot.Manifest})
		if value != "" {
			n++
			if label == "" {
				label = slot.Title
			}
			if isServerKey(label) {
				server = len(names) == 0
			} else {
				names = append([]string{label}, names...)
			}
		} else if strings.TrimSpace(providerEnv(slot.Manifest)) != "" {
			n++
			server = len(names) == 0
		}
	}
	title := "No secrets"
	if n == 1 {
		title = "1 secret"
	} else if n > 1 {
		title = fmt.Sprintf("%d secrets", n)
	}
	sub := "Values stay in your vault."
	if len(names) == 0 && server {
		sub = serverKeyLabel
	}
	switch len(names) {
	case 0:
	case 1:
		sub = "From your vault · " + names[0]
	default:
		sub = fmt.Sprintf("From your vault · %s and %d more", names[0], len(names)-1)
	}
	return title, sub
}

func (s *Server) routineGlance(r *http.Request, user store.User, agent store.Agent, now time.Time, loc *time.Location) (string, string) {
	rows, err := s.store.ListRoutines(r.Context(), user.ID, agent.ID)
	if err != nil {
		return "Routines", "Open"
	}
	n := 0
	var next time.Time
	for _, row := range rows {
		if row.DeletedAt != "" {
			continue
		}
		n++
		if !row.Enabled || row.NextRunAt == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, row.NextRunAt)
		if err != nil {
			continue
		}
		if next.IsZero() || t.Before(next) {
			next = t
		}
	}
	title := "No routines"
	if n == 1 {
		title = "1 routine"
	} else if n > 1 {
		title = fmt.Sprintf("%d routines", n)
	}
	sub := "Nothing scheduled"
	if !next.IsZero() {
		sub = "Next: " + next.In(loc).Format("Mon 3:04 PM")
	}
	_ = now
	return title, sub
}

func (s *Server) fileGlance(r *http.Request, user store.User, agent store.Agent, loc *time.Location) (string, string) {
	n := 0
	var latest time.Time
	name := ""
	if rows, err := s.store.ListCached(r.Context(), user.ID, agent.ID); err == nil {
		for _, row := range rows {
			n++
			if row.SeenAt.After(latest) {
				latest = row.SeenAt
				name = row.Name
			}
		}
	}
	if rows, err := s.store.ListUploads(r.Context(), user.ID, agent.ID); err == nil {
		for _, row := range rows {
			n++
			when := row.CreatedAt
			if row.SeenAt.After(when) {
				when = row.SeenAt
			}
			if when.After(latest) {
				latest = when
				name = row.Name
			}
		}
	}
	title := "No files"
	if n == 1 {
		title = "1 file"
	} else if n > 1 {
		title = fmt.Sprintf("%d files", n)
	}
	sub := "None yet"
	if name != "" && !latest.IsZero() {
		sub = "Latest: " + name + ", " + latest.In(loc).Format("3:04 PM")
	}
	return title, sub
}

func (s *Server) fillApprovals(r *http.Request, user store.User, agent store.Agent, p *page) {
	s.fillApprovalsCtx(r.Context(), user, agent, from(r).CSRF, p)
}

func (s *Server) fillApprovalsCtx(ctx context.Context, user store.User, agent store.Agent, csrf string, p *page) {
	rows, err := s.store.ListAgentApprovals(ctx, user.ID, agent.ID)
	if err != nil {
		return
	}
	loc := userLocation(user.Timezone)
	now := s.store.Now()
	pres := s.newApprovalPresenter(ctx, user, csrf)
	var earlier []earlierCard
	for i, row := range rows {
		card := pres.present(row)
		if row.Status == "expired" {
			card.Line = "No answer in 10 min, denied"
		}
		if row.Status == "pending" && row.Origin == "web" {
			p.ApprovalsWaiting = append(p.ApprovalsWaiting, card)
			continue
		}
		if card.Fold == "" {
			card.Fold = "Waiting"
		}
		card.Hist = true
		card.Find = approvalFind(card)
		earlier = append(earlier, earlierCard{view: card, stamp: historyStamp(row), ord: i})
	}
	if connects, err := s.store.ListConnectApprovals(ctx, user.ID, agent.ID, time.Unix(0, 0)); err == nil {
		for _, row := range connects {
			if row.Status != "pending" {
				continue
			}
			p.ApprovalsWaiting = append(p.ApprovalsWaiting, s.presentConnect(user, row, csrf))
		}
	}
	// Oldest waiting first. Earlier is newest decision first, grouped by
	// the person's local date. The first page stays short. The rest stay
	// in the page so search can still open an older approval.
	sort.SliceStable(earlier, func(i, j int) bool {
		if earlier[i].stamp != earlier[j].stamp {
			return earlier[i].stamp > earlier[j].stamp
		}
		return earlier[i].ord > earlier[j].ord
	})
	p.ApprovalHistoryPage = approvalHistoryPage
	p.ApprovalDays, p.ApprovalEarlierMore = groupApprovalDays(earlier, approvalHistoryPage, now, loc)
	if p.ApprovalEarlierMore {
		p.ApprovalEarlierNote = fmt.Sprintf("Showing %d of %d", approvalHistoryPage, len(earlier))
	}
}

// earlierCard is one settled approval before it is grouped by day.
type earlierCard struct {
	view  cardView
	stamp string
	ord   int
}

func historyStamp(row store.Approval) string {
	if row.DecidedAt != "" && row.Status != "pending" {
		return row.DecidedAt
	}
	return row.CreatedAt
}

// groupApprovalDays buckets history newest-first and hides cards past page.
func groupApprovalDays(earlier []earlierCard, page int, now time.Time, loc *time.Location) ([]approvalDayGroup, bool) {
	if page < 1 {
		page = approvalHistoryPage
	}
	var days []approvalDayGroup
	shown := 0
	for _, item := range earlier {
		key, label := approvalDayLabel(item.stamp, now, loc)
		card := item.view
		if shown >= page {
			card.Hidden = true
		} else {
			shown++
		}
		if extra := strings.ToLower(label); extra != "" {
			card.Find = strings.TrimSpace(card.Find + " " + extra)
		}
		if len(days) == 0 || days[len(days)-1].key != key {
			days = append(days, approvalDayGroup{Label: label, key: key})
		}
		last := &days[len(days)-1]
		last.Cards = append(last.Cards, card)
	}
	for i := range days {
		visible := false
		for _, card := range days[i].Cards {
			if !card.Hidden {
				visible = true
				break
			}
		}
		days[i].Hidden = !visible
	}
	return days, len(earlier) > page
}

func approvalDayLabel(stamp string, now time.Time, loc *time.Location) (key, label string) {
	t, ok := inZone(stamp, loc)
	if !ok {
		return "", "Earlier"
	}
	if loc == nil {
		loc = userLocation("")
	}
	now = now.In(loc)
	key = t.Format("2006-01-02")
	switch key {
	case now.Format("2006-01-02"):
		return key, "Today"
	case now.AddDate(0, 0, -1).Format("2006-01-02"):
		return key, "Yesterday"
	}
	if t.Year() == now.Year() {
		return key, t.Format("Jan 2")
	}
	return key, t.Format("Jan 2, 2006")
}

func approvalFind(card cardView) string {
	parts := []string{card.Tool, card.Fold, card.Line, card.When, card.From, card.Extra}
	for _, arg := range card.Args {
		parts = append(parts, arg.Key)
		if !arg.Hidden {
			parts = append(parts, arg.Value)
		}
	}
	return strings.ToLower(strings.Join(parts, " "))
}

// approvalsSyncHTML is the approvals list, tab count, and header pill.
// Callers append it only when the fragment changed, so an unrelated
// activity tick does not remount the pane.
func (s *Server) approvalsSyncHTML(ctx context.Context, user store.User, agentID, csrf string) (string, error) {
	agent, err := s.store.GetAgent(ctx, user.ID, agentID)
	if err != nil {
		return "", err
	}
	p := page{
		Agent:   presentAgent(agent, true, userLocation(user.Timezone)),
		CSRF:    csrf,
		SwapOOB: true,
	}
	s.fillApprovalsCtx(ctx, user, agent, csrf, &p)
	return execTemplate("approvalsSync", p)
}

func (s *Server) fillToasts(w http.ResponseWriter, r *http.Request, current string, p *page) {
	rows, err := s.store.ListPendingApprovals(r.Context(), p.User.ID)
	if err != nil {
		return
	}
	seen := toastedSet(r)
	var fresh []string
	for _, row := range rows {
		if row.AgentID == current || seen[row.ID] {
			continue
		}
		tool := row.Tool
		if tool == "" {
			tool = "a tool"
		}
		p.Toasts = append(p.Toasts, toastView{
			AgentName: agentLabel(*p, row.AgentID),
			Tool:      tool,
			Href:      "/agents/" + url.PathEscape(row.AgentID) + "?panel=approvals#appr-" + row.ID,
		})
		fresh = append(fresh, row.ID)
	}
	if len(fresh) > 0 {
		rememberToasts(w, r, fresh)
	}
}

func agentLabel(p page, id string) string {
	if p.Agent.ID == id && p.Agent.Name != "" {
		return p.Agent.Name
	}
	for _, sec := range p.Sections {
		for _, a := range sec.Agents {
			if a.ID == id && a.Name != "" {
				return a.Name
			}
		}
	}
	return "An agent"
}

func toastedSet(r *http.Request) map[string]bool {
	out := map[string]bool{}
	c, err := r.Cookie(toastCookie)
	if err != nil {
		return out
	}
	for _, id := range strings.Split(c.Value, ",") {
		id = strings.TrimSpace(id)
		if id != "" {
			out[id] = true
		}
	}
	return out
}

func rememberToasts(w http.ResponseWriter, r *http.Request, fresh []string) {
	var ids []string
	if c, err := r.Cookie(toastCookie); err == nil {
		for _, id := range strings.Split(c.Value, ",") {
			id = strings.TrimSpace(id)
			if id != "" {
				ids = append(ids, id)
			}
		}
	}
	have := map[string]bool{}
	for _, id := range ids {
		have[id] = true
	}
	for _, id := range fresh {
		if id == "" || have[id] {
			continue
		}
		ids = append(ids, id)
		have[id] = true
	}
	if len(ids) > 40 {
		ids = ids[len(ids)-40:]
	}
	http.SetCookie(w, &http.Cookie{
		Name:     toastCookie,
		Value:    strings.Join(ids, ","),
		Path:     "/",
		MaxAge:   86400,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) approvalsLive(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	rows, err := s.store.ListPendingApprovals(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	current := r.URL.Query().Get("agent")
	seen := toastedSet(r)
	var due []store.Approval
	for _, row := range rows {
		if row.AgentID == current || seen[row.ID] {
			continue
		}
		due = append(due, row)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if len(due) == 0 {
		w.WriteHeader(http.StatusOK)
		return
	}
	names := map[string]string{}
	if agents, aerr := s.store.ListAgents(r.Context(), user.ID); aerr == nil {
		for _, a := range agents {
			names[a.ID] = a.Name
		}
	}
	p := page{User: user}
	var added []string
	for _, row := range due {
		name := names[row.AgentID]
		if name == "" {
			name = "An agent"
		}
		tool := row.Tool
		if tool == "" {
			tool = "a tool"
		}
		p.Toasts = append(p.Toasts, toastView{
			AgentName: name,
			Tool:      tool,
			Href:      "/agents/" + url.PathEscape(row.AgentID) + "?panel=approvals",
		})
		added = append(added, row.ID)
	}
	if len(added) > 0 {
		rememberToasts(w, r, added)
	}
	_ = s.render(w, http.StatusOK, "toastList", p)
}

func relAge(stamp string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return ""
	}
	d := now.Sub(t)
	if d < time.Minute {
		return "just now"
	}
	m := int(d / time.Minute)
	if m < 60 {
		return fmt.Sprintf("%d min", m)
	}
	h := m / 60
	if h < 48 {
		return fmt.Sprintf("%d h", h)
	}
	return fmt.Sprintf("%d d", h/24)
}
