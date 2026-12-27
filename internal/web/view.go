package web

import (
	"fmt"
	"html/template"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/store"
)

type cellView struct {
	Digit string
	Class string
}

type machineView struct {
	Lead, LastWake, FirstRunning                     string
	ShowFirst                                        bool
	CanStart, CanPause, CanWake, CanRetry, CanDelete bool
	State                                            string
	Estimate                                         string
	ShowPricing                                      bool
	RegionLabel                                      string
	HostKind                                         string
	HostCapacity                                     string
	HostCPU                                          int
	HostMemoryMiB                                    int
	MaxMemoryGiB                                     string
	FlexibleSizing                                   bool
	CanResizeInPlace                                 bool
	CPUInput                                         string
	MemoryGiBInput                                   string
	ContainerID                                      string
	PauseCopy                                        string
	RefreshNote                                      string
	StateNote                                        string
}

type usageLine struct {
	Name, Amount, Href string
}

type agentView struct {
	ID, Name, Title, Letter, Color, Dot, Sub, SubClass string
	Model, Status, ChipClass, ChipLabel, ChipMeta      string
	SizeLabel, IdleLabel, Created                      string
	Approvals, Unread                                  int
	On, Avatar, Checked, Shared                        bool
	ActSub                                             template.HTML
	// PlaceID is the shared card's section for this viewer.
	// Empty keeps the card in Agents. A pin does not set it.
	PlaceID string
}

type sectionView struct {
	ID, Name, Kind string
	Collapsed      bool
	Agents         []agentView
	Groups         []groupLink
}

// sectionWrap is one sidebar section plus the page fields its forms need.
type sectionWrap struct {
	Section sectionView
	CSRF    string
	OOB     bool
}

type chipView struct {
	Name string
}

type fileLinkView struct {
	Name, Meta, Open, Download string
}

type msgView struct {
	ID, Author, Body, Text, Color, Letter, Stamp, Day, At, Name string
	Origin                                                      string
	ShowDay                                                     bool
	HasCard                                                     bool
	Card                                                        cardView
	HasCardGroup                                                bool
	CardGroup                                                   []cardView
	Prompt, Marker, Hide, Waiting, Sys, Pre, Desktop            bool
	Wait                                                        string
	Href, Pill, PillClass, Sub                                  string
	Chips                                                       []chipView
	PathLines                                                   []string
	Steps                                                       []string
	File                                                        *fileLinkView
	PageCards                                                   []pageLinkView
	HTML, Log                                                   template.HTML
	Copy                                                        string
	EmojiOnly                                                   bool
	Reactions                                                   []reactionView
	EmojiPicker                                                 *emojiPickerView
}

type threadView struct {
	Title, Href string
	On          bool
}

type memberView struct {
	ID, Name, Email, Role string
	You, Checked          bool
}

// personPage is one workspace person an owner can manage.
type personPage struct {
	ID, Name, Email, Role, RoleValue, Section string
	Confirm                                   bool
	Own, Access                               []agentView
	PendingID                                 string
}

type inviteView struct {
	ID, Email, Name, When string
}

type groupLink struct {
	ID, Title, Href, Letter, Sub string
	On, Pinned                   bool
}

type groupPage struct {
	ID, Title, Who, Note, ConfirmID, SectionID, Letter, Place string
	Poll, Owner, Pinned, Busy, Confirming, NeedsAgents        bool
	Agents                                                    []agentView
}

type cliTokView struct {
	ID, Prefix, Created, LastUsed, Status string
	Revoked, Unseen                       bool
}

type liveView struct {
	RunID, Color, Letter, Text, Error, CSRF, Status string
	AgentID, AgentName                              string
	Failed, HideAct                                 bool
	After                                           int
	Cards                                           []cardView
	SecretCards                                     []cardView
	HTML, Blocks, Tail, Act, Tools, Side, Log       template.HTML
	CalmTitle, CalmLine, CalmRetry, CalmSecond      string
	CalmWake                                        bool
	Note                                            string
}

type cardView struct {
	ID, RunID, Tool, Line, CSRF, When, At                         string
	Extra, From, Reason, SettingsURL, SpoofWarning                string
	SubmitURL, DeclineURL, ApproveURL, DenyURL, AlwaysURL         string
	FieldLabel, SubmitLabel, Fold, Find                           string
	Args                                                          []argView
	Pending, ReadOnly, Approved, Secret, OOB, Hist, Hidden, Grant bool
	NeedsValue, OAuth                                             bool
}

type chromeView struct {
	AgentID        string
	RunID          string
	AgentApprovals int
	Total          int
	Unread         int
	Tail           string
	Act            template.HTML
	HideAct        bool
	Shared         bool
}

// approvalDayGroup is one date in the Earlier list, newest day first.
type approvalDayGroup struct {
	Label  string
	Hidden bool
	Cards  []cardView
	key    string
}

type argView struct {
	Key, Value, Short string
	Hidden, Long      bool
}

type sessView struct {
	CurrentLine string
	OtherLine   string
	OtherCount  int
	Confirm     string
}

type page struct {
	Title               string
	Theme               string
	CSRF                string
	BodyClass           string
	Page                string
	Nav                 string
	ShowNav             bool
	Pane                bool
	Empty               bool
	User                store.User
	HasUser             bool
	Initials            string
	Sections            []sectionView
	Approvals           int
	OtherApprovals      int
	AgentCount          int
	Usage               string
	UsageLines          []usageLine
	ModelUsage          modelUsageView
	AgentBudget         agentBudgetView
	ShowPricing         bool
	HostKind            string
	HostCapacity        string
	HasMultipleHosts    bool
	HasMicroVMHost      bool
	HasDockerHost       bool
	DockerCapacity      string
	Glance              []glanceRow
	AgentPages          []pageLinkView
	OwnedPages          []pageLinkView
	SharedPages         []pageLinkView
	Doc                 hostedView
	ModelTitle          string
	ModelSub            string
	ModelFallbacks      string
	ApprovalsWaiting    []cardView
	ApprovalDays        []approvalDayGroup
	ApprovalHistoryPage int
	ApprovalEarlierMore bool
	ApprovalEarlierNote string
	Toasts              []toastView
	Agent               agentView
	HasAgent            bool
	Shared              bool
	SharedNoMachine     bool
	Poll                string
	SharePlace          string
	ShareSection        string
	SharePinned         bool
	ShareOwner          string
	ShareJob            string
	ShareModel          string
	Messages            []msgView
	Lives               []liveView
	Tab                 string
	Notice              string
	EditName            bool
	Sessions            sessView
	Email               string
	Remember            bool
	Code                string
	Cells               []cellView
	OTPBad              bool
	Banner              bool
	BannerLead          string
	BannerRest          string
	BannerIcon          string
	Hint                string
	Locked              bool
	LockRFC             string
	LockLabel           string
	StubTitle           string
	StubBody            string
	FormError           string
	AgentForm           agentForm
	Machine             machineView
	Replace             replaceView
	StartMachine        bool
	CLIBlob             string
	CLINote             string
	CLIName             string
	CLITokens           []cliTokView
	Threads             []threadView
	ThreadID            string
	CanSaveThread       bool
	SaveThread          saveThreadView
	VoiceTranscribeURL  string
	RosterNote          string
	Cards               []cardView
	SecretCards         []cardView
	Text                string
	RoleLine            string
	PasswordOn          string
	TwoFactorOn         bool
	TOTPSecret          string
	TOTPURL             string
	Members             []memberView
	Invites             []inviteView
	CanInvite           bool
	InviteLink          string
	InviteEmail         string
	ResetInvite         bool
	StewardOf           string
	Person              personPage
	InviteSecret        string
	InviteURL           string
	PathToken           string
	QuotaMachines       string
	QuotaUploads        string
	Groups              []groupLink
	GroupsFolded        bool
	SideOOB             bool
	Group               groupPage
	Routines            routinePanel
	Run                 runBar
	PendingTool         string
	Vault               vaultView
	Connections         connPage
	Notifications       notifyPage
	Panel               string
	Computer            bool
	ComputerLabel       string
	BrowserOnly         bool
	VisionSnapshots     bool
	Desk                string
	LowSpace            bool
	Files               filesPanel
	Memory              memoryPanel
	SearchQuery         string
	SearchAgents        []agentView
	FileHits            []fileHitView
	DocHits             []docHitView
	Docs                docsPageView
	Create              createView
	Boot                bootView
	AskJob              bool
	AutoResume          bool
	SwapOOB             bool
	ResumeAct           template.HTML
	ResumeErr           string
	ResumePoll          bool
	ResumeChrome        bool
	ResumeClearAct      bool
	Update              updatePanel
	Refresh             string
	AcctOOB             bool
}

func finish(p page) page {
	switch p.Page {
	case "home":
		p.BodyClass = "p-list no-bnav"
		p.ShowNav = false
		p.Nav = ""
	case "first":
		p.BodyClass = "p-main"
		p.ShowNav = true
		p.Nav = "agents"
	case "create":
		p.BodyClass = "p-chat"
	case "save-thread":
		p.BodyClass = "p-main no-bnav"
	case "chat":
		p.BodyClass = "p-chat"
		if (p.Pane || p.Panel != "" || p.Vault.Panel) && !p.Run.On {
			p.BodyClass += " p-slide"
		}
		if p.Panel == "files" || p.Files.View != "" {
			p.BodyClass += " p-files"
			if p.Files.Detail != nil {
				p.BodyClass += " p-file"
			}
		}
		if p.Vault.Panel {
			p.BodyClass += " vault-open"
		}
		if p.Run.On {
			p.BodyClass += " p-run"
		}
		if p.Vault.Drawer {
			p.BodyClass += " p-drawer"
		}
		if p.Vault.ModalOpen {
			p.BodyClass += " p-modal"
		}
		if p.Replace.Confirm || p.Replace.RollbackConfirm {
			p.BodyClass += " p-confirm"
		}
		p.Tab = "chat"
	case "secrets":
		p.BodyClass = "p-main no-bnav"
		if p.Vault.Drawer {
			p.BodyClass += " p-drawer"
		}
		if p.Vault.ModalOpen {
			p.BodyClass += " p-modal"
		}
	case "machine", "agent-routines", "agent-files":
		p.BodyClass = "p-chat"
		if p.Replace.Confirm || p.Replace.RollbackConfirm {
			p.BodyClass += " p-confirm"
		}
	case "settings", "password", "stub", "new", "edit", "connections", "notifications", "group-new", "pages", "page", "person", "docs":
		p.BodyClass = "p-main no-bnav"
	case "group":
		p.BodyClass = "p-chat"
		if p.Pane || p.Panel != "" {
			p.BodyClass += " p-slide"
		}
	case "approvals", "routines", "files", "usage":
		p.BodyClass = "p-main"
		p.ShowNav = true
		p.Nav = p.Page
	case "auth":
		p.BodyClass = "p-auth"
	}
	if p.Routines.On {
		if !strings.Contains(p.BodyClass, "p-chat") {
			p.BodyClass = "p-chat " + p.BodyClass
		}
		if !strings.Contains(p.BodyClass, "panel-routines") {
			p.BodyClass += " panel-routines"
		}
		if p.Run.On {
			if !strings.Contains(p.BodyClass, "p-run") {
				p.BodyClass += " p-run"
			}
		} else if !strings.Contains(p.BodyClass, "p-slide") {
			p.BodyClass += " p-slide"
		}
	}
	if p.Theme == "" {
		p.Theme = "system"
	}
	return p
}

func initials(name string) string {
	parts := strings.Fields(name)
	if len(parts) == 0 {
		return "?"
	}
	if len(parts) == 1 {
		r := []rune(parts[0])
		if len(r) == 0 {
			return "?"
		}
		return strings.ToUpper(string(r[0]))
	}
	a := []rune(parts[0])
	b := []rune(parts[len(parts)-1])
	return strings.ToUpper(string(a[0]) + string(b[0]))
}

func letter(name string) string {
	r := []rune(strings.TrimSpace(name))
	if len(r) == 0 {
		return "?"
	}
	return strings.ToUpper(string(r[0]))
}

func presentAgent(a store.Agent, on bool, loc *time.Location) agentView {
	return presentAgentWithRegion(a, on, loc, host.DefaultRegion)
}

func presentAgentWithRegion(a store.Agent, on bool, loc *time.Location, region string) agentView {
	v := agentView{
		ID: a.ID, Name: a.Name, Title: a.Title, Letter: letter(a.Name), Color: a.Color,
		Model: a.Model, Status: a.Status, Approvals: a.Approvals, Unread: a.Unread, On: on,
		Avatar:    a.AvatarPath != "",
		SizeLabel: sizeLabel(a.Size), IdleLabel: idleLabel(a.IdleTimeout),
		Created: monthDay(a.CreatedAt, loc),
	}
	if v.Color == "" {
		v.Color = "c0"
	}
	v.Sub, v.SubClass = agentSub(a)
	v.Dot, v.ChipClass, v.ChipLabel, v.ChipMeta = statusBitsWithRegion(a, region)
	return v
}

func agentSub(a store.Agent) (string, string) {
	switch a.Status {
	case "paused":
		return joinDot(a.Title, "Paused"), ""
	case "failed":
		return joinDot(a.Title, "Machine failed"), "err"
	case "provisioning":
		label := a.Activity
		if label == "" {
			label = "Starting"
		}
		return joinDot(a.Title, label), "start"
	default:
		if a.Activity != "" {
			return joinDot(a.Title, a.Activity), ""
		}
		return a.Title, ""
	}
}

func joinDot(title, state string) string {
	if title == "" {
		return state
	}
	return title + " · " + state
}

func statusBits(a store.Agent) (dot, class, label, meta string) {
	return statusBitsWithRegion(a, host.DefaultRegion)
}

func statusBitsWithRegion(a store.Agent, region string) (dot, class, label, meta string) {
	if strings.TrimSpace(region) == "" {
		region = host.DefaultRegion
	}
	meta = region + " · " + sizeLabel(a.Size)
	switch a.Status {
	case "ready":
		return "run", "run", "Running", meta
	case "provisioning":
		label := a.Activity
		if label == "" {
			label = "Starting"
		}
		return "start", "start", label, region
	case "paused":
		return "pause", "pause", "Paused", meta
	case "failed":
		return "err", "err", "Failed", region
	default:
		return "pause", "pause", "Draft", "no machine yet"
	}
}

func sizeLabel(size string) string {
	switch size {
	case "1:2048", "":
		return "1 vCPU / 2 GiB"
	case "2:4096":
		return "2 vCPU / 4 GiB"
	case "8:16384":
		return "8 vCPU / 16 GiB"
	case host.UnlimitedSize:
		return "Shared host"
	}
	cpu, mem, ok := host.ParseFlexSize(size)
	if !ok {
		return size
	}
	switch {
	case cpu == 0 && mem == 0:
		return "Shared host"
	case cpu == 0:
		return "Shared CPU / " + formatMemoryMiB(mem)
	case mem == 0:
		return fmt.Sprintf("%d vCPU / Shared RAM", cpu)
	default:
		return fmt.Sprintf("%d vCPU / %s", cpu, formatMemoryMiB(mem))
	}
}

func formatMemoryMiB(memMiB int) string {
	if memMiB <= 0 {
		return "Shared RAM"
	}
	if memMiB%1024 == 0 {
		return fmt.Sprintf("%d GiB", memMiB/1024)
	}
	if memMiB%512 == 0 {
		return fmt.Sprintf("%.1f GiB", float64(memMiB)/1024.0)
	}
	return fmt.Sprintf("%d MiB", memMiB)
}

func formatHostMemory(memMiB int) string {
	if memMiB <= 0 {
		return ""
	}
	if memMiB%1024 == 0 {
		return fmt.Sprintf("%d GiB", memMiB/1024)
	}
	return fmt.Sprintf("%.1f GiB", float64(memMiB)/1024.0)
}

func hostCapacityText(meta host.HostInfo) string {
	if meta.HostCPU > 0 && meta.HostMemoryMiB > 0 {
		return fmt.Sprintf("%d vCPU / %s", meta.HostCPU, formatHostMemory(meta.HostMemoryMiB))
	}
	if meta.HostCPU > 0 {
		return fmt.Sprintf("%d vCPU", meta.HostCPU)
	}
	if meta.HostMemoryMiB > 0 {
		return formatHostMemory(meta.HostMemoryMiB) + " RAM"
	}
	return ""
}

func maxMemoryGiBInput(memMiB int) string {
	if memMiB <= 0 {
		return ""
	}
	if memMiB%1024 == 0 {
		return strconv.Itoa(memMiB / 1024)
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.1f", math.Floor(float64(memMiB)/102.4)/10.0), "0"), ".")
}

func flexInputValues(size string) (cpuVal, memGiBVal string) {
	cpu, mem, ok := host.ParseFlexSize(size)
	if !ok {
		return "", ""
	}
	if cpu > 0 {
		cpuVal = strconv.Itoa(cpu)
	}
	if mem > 0 {
		if mem%1024 == 0 {
			memGiBVal = strconv.Itoa(mem / 1024)
		} else {
			memGiBVal = strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", float64(mem)/1024.0), "0"), ".")
		}
	}
	return cpuVal, memGiBVal
}

func parseFlexResourceForm(cpuRaw, memGiBRaw, sizeRaw string, meta host.HostInfo) (size string, cpu, memMiB int, errMsg string) {
	cpuRaw = strings.TrimSpace(cpuRaw)
	memGiBRaw = strings.TrimSpace(memGiBRaw)
	sizeRaw = strings.TrimSpace(sizeRaw)

	if cpuRaw == "" && memGiBRaw == "" && sizeRaw != "" {
		c, m, ok := host.ParseFlexSize(sizeRaw)
		if !ok {
			return "", 0, 0, "Choose valid CPU and memory limits, or leave blank for shared host resources."
		}
		cpu, memMiB = c, m
	} else {
		if cpuRaw != "" {
			c, err := strconv.Atoi(cpuRaw)
			if err != nil || c < 0 || c > host.MaxFlexCPU {
				return "", 0, 0, "CPU limit must be a whole number (0 or blank for shared host)."
			}
			cpu = c
		}
		if memGiBRaw != "" {
			gib, err := strconv.ParseFloat(memGiBRaw, 64)
			if err != nil || math.IsNaN(gib) || math.IsInf(gib, 0) || gib < 0 {
				return "", 0, 0, "Memory limit must be a number in GiB (0 or blank for shared host)."
			}
			if gib > 0 {
				memMiB = int(math.Round(gib * 1024))
				if memMiB < host.MinFlexMemoryMiB {
					return "", 0, 0, "Memory limit must be at least 0.5 GiB, or leave blank for shared host."
				}
				if memMiB > host.MaxFlexMemoryMiB {
					return "", 0, 0, "Memory limit is too large."
				}
			}
		}
	}

	if meta.HostCPU > 0 && cpu > meta.HostCPU {
		return "", 0, 0, fmt.Sprintf("CPU limit cannot exceed this host's %d vCPU.", meta.HostCPU)
	}
	if meta.HostMemoryMiB > 0 && memMiB > meta.HostMemoryMiB {
		return "", 0, 0, fmt.Sprintf("Memory limit cannot exceed this host's %s RAM.", formatHostMemory(meta.HostMemoryMiB))
	}
	return host.FormatSize(cpu, memMiB), cpu, memMiB, ""
}

func idleLabel(sec int) string {
	if sec <= 0 {
		sec = 900
	}
	if sec%3600 == 0 {
		h := sec / 3600
		if h == 1 {
			return "After 1 hour idle"
		}
		return fmt.Sprintf("After %d hours idle", h)
	}
	return fmt.Sprintf("After %d min idle", sec/60)
}

var webLocCache sync.Map

func loadLocation(name string) (*time.Location, error) {
	if v, ok := webLocCache.Load(name); ok {
		return v.(*time.Location), nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, err
	}
	actual, _ := webLocCache.LoadOrStore(name, loc)
	return actual.(*time.Location), nil
}

func userLocation(name string) *time.Location {
	if name == "" {
		name = "America/Denver"
	}
	loc, err := loadLocation(name)
	if err != nil {
		loc, err = loadLocation("America/Denver")
		if err != nil {
			return time.UTC
		}
	}
	return loc
}

func inZone(stamp string, loc *time.Location) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return time.Time{}, false
	}
	if loc == nil {
		loc = userLocation("")
	}
	return t.In(loc), true
}

func monthDay(stamp string, loc *time.Location) string {
	t, ok := inZone(stamp, loc)
	if !ok {
		return ""
	}
	return t.Format("Jan 2")
}

func clockStamp(stamp string, loc *time.Location) string {
	t, ok := inZone(stamp, loc)
	if !ok {
		return ""
	}
	return t.Format("Jan 2, 3:04 PM")
}

func clockLabel(stamp string, loc *time.Location) string {
	t, ok := inZone(stamp, loc)
	if !ok {
		return ""
	}
	return t.Format("3:04 PM")
}

func dayLabel(stamp string, now time.Time, loc *time.Location) string {
	t, ok := inZone(stamp, loc)
	if !ok {
		return ""
	}
	if loc == nil {
		loc = userLocation("")
	}
	if t.Format("2006-01-02") == now.In(loc).Format("2006-01-02") {
		return "Today"
	}
	return t.Format("Jan 2")
}

func otpCells(code string) []cellView {
	out := make([]cellView, 6)
	for i := 0; i < 6; i++ {
		if i < len(code) {
			out[i] = cellView{Digit: string(code[i]), Class: "filled"}
		} else if i == len(code) {
			out[i] = cellView{Class: "now"}
		}
	}
	return out
}

func lockLabel(until, now time.Time) string {
	d := until.Sub(now)
	if d < 0 {
		d = 0
	}
	sec := int((d + time.Second - 1) / time.Second)
	return fmt.Sprintf("%d:%02d", sec/60, sec%60)
}

func triesHint(n int) string {
	if n == 1 {
		return "1 try left, then sign-in pauses for 15 minutes."
	}
	return fmt.Sprintf("%d tries left, then sign-in pauses for 15 minutes.", n)
}

func deviceLabel(ua string) string {
	browser := "Browser"
	switch {
	case strings.Contains(ua, "Edg/"):
		browser = "Edge"
	case strings.Contains(ua, "Chrome/"):
		browser = "Chrome"
	case strings.Contains(ua, "Firefox/"):
		browser = "Firefox"
	case strings.Contains(ua, "Safari/"):
		browser = "Safari"
	}
	kind := "a laptop"
	switch {
	case strings.Contains(ua, "iPad"):
		kind = "a tablet"
	case strings.Contains(ua, "iPhone"), strings.Contains(ua, "Mobile"):
		kind = "a phone"
	}
	return browser + " on " + kind
}

func roleLine(role, workspace string) string {
	if role == "member" {
		return "Member of " + workspace + " workspace"
	}
	return "Owner of " + workspace + " workspace"
}
