package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/scott/castbot/internal/store"
)

type modelUsageView struct {
	HasTokens       bool
	HasSpend        bool
	MonthTokens     string
	MonthSpend      string
	TodaySpend      string
	AccountDaily    string
	AccountMonthly  string
	AccountDailyHit bool
	AccountMonthHit bool
	Agents          []agentModelUsageRow
	AgentOptions    []agentOptionView
	FallbackSlots   []fallbackSlotView
	HasFallbacks    bool
}

type agentModelUsageRow struct {
	ID         string
	Name       string
	Href       string
	Tokens     string
	MonthSpend string
	TodaySpend string
	DailyCap   string
	MonthlyCap string
	DailyHit   bool
	MonthlyHit bool
}

type agentOptionView struct {
	ID   string
	Name string
}

type agentBudgetView struct {
	HasTokens   bool
	HasSpend    bool
	MonthTokens string
	MonthSpend  string
	TodaySpend  string
	CapSummary  string
	CapReached  bool
}

type budgetBlock struct {
	Scope      string
	Window     string
	SpentMicro int64
	CapMicro   int64
	Message    string
}

func dayStart(now time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = userLocation("")
	}
	local := now.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
}

// checkModelBudget fails closed when an account or agent hard spend cap has
// been reached, or when the budget store cannot be read.
func (s *Server) checkModelBudget(ctx context.Context, userID string, agent store.Agent, provider string) *budgetBlock {
	caps, err := s.store.AgentSpendCaps(ctx, userID, agent.ID)
	if err != nil {
		return &budgetBlock{Message: "Spend cap check failed. Try again shortly."}
	}
	if len(caps) == 0 {
		return nil
	}
	user, err := s.store.GetUser(ctx, userID)
	if err != nil {
		return &budgetBlock{Message: "Spend cap check failed. Try again shortly."}
	}
	loc := userLocation(user.Timezone)
	now := s.store.Now()
	to := now.Add(time.Second)
	dStart := dayStart(now, loc)
	mStart := monthStart(now, loc)

	snap, err := s.store.ModelSpendCapsBatch(ctx, userID, user.WorkspaceID, agent.ID, dStart, mStart, to)
	if err != nil {
		return &budgetBlock{Message: "Spend cap check failed. Try again shortly."}
	}

	for _, capRow := range caps {
		var spent int64
		switch {
		case capRow.Scope == store.CapScopeAgent && capRow.Window == store.CapWindowDaily:
			spent = snap.AgentDaily
		case capRow.Scope == store.CapScopeAgent:
			spent = snap.AgentMonthly
		case capRow.Window == store.CapWindowDaily:
			spent = snap.AccountDaily
		default:
			spent = snap.AccountMonthly
		}
		if spent >= capRow.CapMicro {
			msg := budgetMessage(capRow.Scope, capRow.Window)
			_ = s.store.RecordConnectAudit(context.Background(), userID, "model.budget_exceeded", agent.ID, map[string]any{
				"scope":       capRow.Scope,
				"window":      capRow.Window,
				"spent_micro": spent,
				"cap_micro":   capRow.CapMicro,
				"provider":    provider,
				"model":       agent.Model,
			})
			return &budgetBlock{
				Scope:      capRow.Scope,
				Window:     capRow.Window,
				SpentMicro: spent,
				CapMicro:   capRow.CapMicro,
				Message:    msg,
			}
		}
	}
	return nil
}

func budgetMessage(scope, window string) string {
	period := "Monthly"
	if window == store.CapWindowDaily {
		period = "Daily"
	}
	if scope == store.CapScopeAgent {
		return period + " spend cap reached for this agent."
	}
	return period + " spend cap reached for this account."
}

func writeBudgetExceeded(w http.ResponseWriter, block *budgetBlock) {
	msg := "Spend cap reached."
	if block != nil && block.Message != "" {
		msg = block.Message
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusTooManyRequests)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"type":    "budget_exceeded",
			"message": msg,
		},
	})
}

func (s *Server) fillModelUsage(ctx context.Context, user store.User, p *page) {
	loc := userLocation(user.Timezone)
	now := s.store.Now()
	to := now.Add(time.Second)
	dStart := dayStart(now, loc)
	mStart := monthStart(now, loc)

	monthRows, _ := s.store.ModelUsageIn(ctx, user.ID, "", mStart, to)
	dayRows, _ := s.store.ModelUsageIn(ctx, user.ID, "", dStart, to)
	caps, _ := s.store.ListSpendCaps(ctx, user.ID)
	agents, _ := s.store.ListAgents(ctx, user.ID)

	monthByAgent := map[string]store.ModelUsageSummary{}
	var totalTokens, totalMonthMicro int64
	for _, r := range monthRows {
		monthByAgent[r.AgentID] = r
		totalTokens += r.InputTokens + r.OutputTokens + r.CacheReadTokens + r.CacheWriteTokens
		totalMonthMicro += r.CostMicro
	}
	dayByAgent := map[string]int64{}
	var totalDayMicro int64
	for _, r := range dayRows {
		dayByAgent[r.AgentID] = r.CostMicro
		totalDayMicro += r.CostMicro
	}

	var acctDailyCap, acctMonthCap int64
	agentDailyCap := map[string]int64{}
	agentMonthCap := map[string]int64{}
	for _, c := range caps {
		if c.Scope == store.CapScopeAccount {
			if c.Window == store.CapWindowDaily {
				acctDailyCap = c.CapMicro
			} else {
				acctMonthCap = c.CapMicro
			}
			continue
		}
		if c.Window == store.CapWindowDaily {
			agentDailyCap[c.AgentID] = c.CapMicro
		} else {
			agentMonthCap[c.AgentID] = c.CapMicro
		}
	}

	view := modelUsageView{
		HasTokens:       totalTokens > 0,
		HasSpend:        totalMonthMicro > 0 || totalDayMicro > 0,
		MonthTokens:     formatCount(totalTokens),
		MonthSpend:      formatUSD(totalMonthMicro),
		TodaySpend:      formatUSD(totalDayMicro),
		AccountDaily:    formatCapInput(acctDailyCap),
		AccountMonthly:  formatCapInput(acctMonthCap),
		AccountDailyHit: acctDailyCap > 0 && totalDayMicro >= acctDailyCap,
		AccountMonthHit: acctMonthCap > 0 && totalMonthMicro >= acctMonthCap,
	}

	for _, ag := range agents {
		view.AgentOptions = append(view.AgentOptions, agentOptionView{ID: ag.ID, Name: ag.Name})
		ms := monthByAgent[ag.ID]
		ds := dayByAgent[ag.ID]
		dc := agentDailyCap[ag.ID]
		mc := agentMonthCap[ag.ID]
		toks := ms.InputTokens + ms.OutputTokens + ms.CacheReadTokens + ms.CacheWriteTokens
		if ms.Calls == 0 && dc == 0 && mc == 0 {
			continue
		}
		row := agentModelUsageRow{
			ID:         ag.ID,
			Name:       ag.Name,
			Href:       "/agents/" + url.PathEscape(ag.ID) + "?panel=agent",
			Tokens:     formatCount(toks),
			MonthSpend: formatUSD(ms.CostMicro),
			TodaySpend: formatUSD(ds),
			DailyHit:   dc > 0 && ds >= dc,
			MonthlyHit: mc > 0 && ms.CostMicro >= mc,
		}
		if dc > 0 {
			row.DailyCap = formatUSD(dc)
		}
		if mc > 0 {
			row.MonthlyCap = formatUSD(mc)
		}
		view.Agents = append(view.Agents, row)
	}
	defFallbacks, _ := s.store.GetDefaultFallbackModels(ctx, user.ID)
	view.FallbackSlots = s.buildFallbackSlots(ctx, user.ID, defFallbacks)
	view.HasFallbacks = len(defFallbacks) > 0
	p.ModelUsage = view
}

func (s *Server) fillAgentBudget(ctx context.Context, user store.User, agent store.Agent, p *page) {
	loc := userLocation(user.Timezone)
	now := s.store.Now()
	to := now.Add(time.Second)
	dStart := dayStart(now, loc)
	mStart := monthStart(now, loc)

	monthRows, _ := s.store.ModelUsageIn(ctx, user.ID, agent.ID, mStart, to)
	daySpend, _ := s.store.ModelSpendIn(ctx, user.ID, agent.ID, dStart, to)
	acctDaySpend, _ := s.store.ModelSpendIn(ctx, user.ID, "", dStart, to)
	acctMonthSpend, _ := s.store.ModelSpendIn(ctx, user.ID, "", mStart, to)
	caps, _ := s.store.AgentSpendCaps(ctx, user.ID, agent.ID)

	var toks, monthSpend int64
	if len(monthRows) > 0 {
		r := monthRows[0]
		toks = r.InputTokens + r.OutputTokens + r.CacheReadTokens + r.CacheWriteTokens
		monthSpend = r.CostMicro
	}

	var capParts []string
	reached := false
	for _, c := range caps {
		label := "Monthly"
		spent := monthSpend
		if c.Scope == store.CapScopeAccount {
			spent = acctMonthSpend
		}
		if c.Window == store.CapWindowDaily {
			label = "Daily"
			spent = daySpend
			if c.Scope == store.CapScopeAccount {
				spent = acctDaySpend
			}
		}
		prefix := "Agent"
		if c.Scope == store.CapScopeAccount {
			prefix = "Account"
		}
		capParts = append(capParts, prefix+" "+strings.ToLower(label)+" cap "+formatUSD(c.CapMicro))
		if spent >= c.CapMicro {
			reached = true
		}
	}

	p.AgentBudget = agentBudgetView{
		HasTokens:   toks > 0,
		HasSpend:    monthSpend > 0 || daySpend > 0,
		MonthTokens: formatCount(toks),
		MonthSpend:  formatUSD(monthSpend),
		TodaySpend:  formatUSD(daySpend),
		CapSummary:  strings.Join(capParts, " · "),
		CapReached:  reached,
	}
}

func (s *Server) saveAccountBudget(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Error", http.StatusBadRequest)
		return
	}
	dailyMicro, okDaily := parseUSDOptional(r.FormValue("daily_cap"))
	monthlyMicro, okMonthly := parseUSDOptional(r.FormValue("monthly_cap"))
	if !okDaily || !okMonthly {
		s.renderSettingsBudget(w, r, user, sess, "", "Enter a dollar amount like 5.00, or leave blank to remove a cap.", http.StatusBadRequest)
		return
	}
	if err := s.store.SetSpendCap(r.Context(), user.ID, store.CapScopeAccount, "", store.CapWindowDaily, dailyMicro); err != nil {
		s.renderSettingsBudget(w, r, user, sess, "", "Could not save daily cap.", http.StatusBadRequest)
		return
	}
	if err := s.store.SetSpendCap(r.Context(), user.ID, store.CapScopeAccount, "", store.CapWindowMonthly, monthlyMicro); err != nil {
		s.renderSettingsBudget(w, r, user, sess, "", "Could not save monthly cap.", http.StatusBadRequest)
		return
	}
	s.renderSettingsBudget(w, r, user, sess, "Account spend caps saved.", "", http.StatusOK)
}

func (s *Server) saveAgentBudget(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Error", http.StatusBadRequest)
		return
	}
	agentID := strings.TrimSpace(r.FormValue("agent_id"))
	if agentID == "" {
		s.renderSettingsBudget(w, r, user, sess, "", "Choose an agent.", http.StatusBadRequest)
		return
	}
	if _, err := s.store.GetAgent(r.Context(), user.ID, agentID); s.missing(w, err) {
		return
	}
	if r.FormValue("clear") == "1" {
		_ = s.store.SetSpendCap(r.Context(), user.ID, store.CapScopeAgent, agentID, store.CapWindowDaily, 0)
		_ = s.store.SetSpendCap(r.Context(), user.ID, store.CapScopeAgent, agentID, store.CapWindowMonthly, 0)
		s.renderSettingsBudget(w, r, user, sess, "Agent spend caps removed.", "", http.StatusOK)
		return
	}
	dailyMicro, okDaily := parseUSDOptional(r.FormValue("daily_cap"))
	monthlyMicro, okMonthly := parseUSDOptional(r.FormValue("monthly_cap"))
	if !okDaily || !okMonthly {
		s.renderSettingsBudget(w, r, user, sess, "", "Enter a dollar amount like 5.00, or leave blank to remove a cap.", http.StatusBadRequest)
		return
	}
	if err := s.store.SetSpendCap(r.Context(), user.ID, store.CapScopeAgent, agentID, store.CapWindowDaily, dailyMicro); err != nil {
		s.renderSettingsBudget(w, r, user, sess, "", "Could not save agent daily cap.", http.StatusBadRequest)
		return
	}
	if err := s.store.SetSpendCap(r.Context(), user.ID, store.CapScopeAgent, agentID, store.CapWindowMonthly, monthlyMicro); err != nil {
		s.renderSettingsBudget(w, r, user, sess, "", "Could not save agent monthly cap.", http.StatusBadRequest)
		return
	}
	s.renderSettingsBudget(w, r, user, sess, "Agent spend caps saved.", "", http.StatusOK)
}

func (s *Server) renderSettingsBudget(w http.ResponseWriter, r *http.Request, user store.User, sess store.Session, notice, formErr string, status int) {
	if !wantsFragment(r) && status == http.StatusOK {
		http.Redirect(w, r, "/settings#usage", http.StatusSeeOther)
		return
	}
	p, err := s.settingsView(r, user, sess)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p.Notice = notice
	p.FormError = formErr
	if wantsFragment(r) {
		w.Header().Set("HX-Push-Url", "/settings#usage")
	}
	s.writePage(w, r, status, "settingsMainHX", p)
}

// parseUSDOptional parses a blank string as 0 (unset) or a positive USD string
// with up to 2 decimal places into microdollars.
func parseUSDOptional(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, true
	}
	s = strings.TrimPrefix(s, "$")
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		return 0, false
	}
	wholePart, fracPart, hasDot := strings.Cut(s, ".")
	if hasDot && strings.Contains(fracPart, ".") {
		return 0, false
	}
	if wholePart == "" && fracPart == "" {
		return 0, false
	}
	var dollars int64
	if wholePart != "" {
		if len(wholePart) > 7 {
			return 0, false
		}
		v, err := strconv.ParseInt(wholePart, 10, 64)
		if err != nil || v < 0 {
			return 0, false
		}
		dollars = v
	}
	var cents int64
	if hasDot {
		if len(fracPart) == 0 || len(fracPart) > 2 {
			return 0, false
		}
		if len(fracPart) == 1 {
			fracPart += "0"
		}
		v, err := strconv.ParseInt(fracPart, 10, 64)
		if err != nil || v < 0 {
			return 0, false
		}
		cents = v
	}
	micro := dollars*1_000_000 + cents*10_000
	if micro <= 0 || micro > store.MaxSpendCapMicro {
		return 0, false
	}
	return micro, true
}

func formatCapInput(micro int64) string {
	if micro <= 0 {
		return ""
	}
	cents := (micro + 5000) / 10000
	dollars := cents / 100
	rest := cents % 100
	return strconv.FormatInt(dollars, 10) + "." + twoDigits(int(rest))
}

func formatCount(n int64) string {
	if n < 0 {
		n = 0
	}
	s := strconv.FormatInt(n, 10)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
	}
	for i := rem; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}
