package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/scott/castbot/internal/castcfg/modellist"
	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/notify"
	"github.com/scott/castbot/internal/run"
	"github.com/scott/castbot/internal/runtime"
	"github.com/scott/castbot/internal/store"
)

const (
	csp = "default-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; script-src 'self'; manifest-src 'self'; worker-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'"

	cookieSession = "castbot_session"
	cookieCSRF    = "castbot_csrf"
	cookiePending = "castbot_pending"
	cookieDevice  = "castbot_device"
)

type ctxKey int

const stateKey ctxKey = 1

type requestState struct {
	Session *store.Session
	User    *store.User
	CSRF    string
}

// Server is the HTTP application. It never queries SQLite itself.
type Server struct {
	store  *store.Store
	key    []byte
	client runtime.Client
	runs   *run.Runner
	cancel context.CancelFunc
	ka     time.Duration

	mu           sync.Mutex
	machine      host.AgentHost
	image        string
	controlURL   string
	defaultHost  string
	hosts        map[string]hostBinding
	publicURL    string
	publicURLSet bool
	dataDir      string
	trusted      []*net.IPNet
	base         context.Context
	prov         sync.WaitGroup
	gitBase      string
	gitHTTP      *http.Client

	reloadMu sync.Mutex
	reloads  map[string]*reloadGate
	reloadWG sync.WaitGroup

	devEcho         bool
	explicitRuntime bool
	updateSet       bool
	updateVersion   string
	updateCommit    string
	updateEnv       string
	updateCache     string
	updateApply     func(context.Context) error
	updateCheck     func(context.Context) error
	log             *slog.Logger
	// modelProxyUpstream replaces the provider base URL. Tests set it.
	// An empty value uses the manifest URL.
	modelProxyUpstream     string
	modelProviderUpstreams map[string]string
	modelHeaderTimeout     time.Duration
	modelMu                sync.Mutex
	// autoFinished counts completed autoPermission calls. Tests wait on it.
	autoFinished  atomic.Uint32
	modelHits     map[string][]time.Time
	modelInflight map[string]int
	modelRate     int
	modelWindow   time.Duration
	modelConc     int
	recMu         sync.Mutex
	recKind       string
	recDelay      time.Duration
	recEvery      time.Duration

	approvalFor        time.Duration
	approvalVer        atomic.Uint64
	restartDenialsDone atomic.Bool
	emailPolling       atomic.Bool
	expireMu           sync.Mutex
	sweepMu            sync.Mutex
	sweeping           bool
	deferMu            sync.Mutex
	deferLogged        map[string]string
	vaultMu            sync.Mutex
	vaultReload        map[string]vaultNote

	sideMu      sync.Mutex
	sideNew     map[string][]string
	sideRefresh map[string]struct{}
	// chromeRefresh marks open runs whose machine chip should update.
	chromeRefresh map[string]struct{}

	createMu    sync.Mutex
	createAt    map[string]*sync.Mutex
	settleMu    sync.Mutex
	settleAt    map[string]*settleLock
	settledRuns map[string]struct{}
	busyMu      sync.Mutex
	busy        map[string]struct{}
	denyMu      sync.Mutex
	denyNext    map[string]time.Time
	denyFails   map[string]int
	journalMu   sync.Mutex
	journalFail map[string]int
	pauseMu     sync.Mutex
	pauseGen    map[string]int64
	sweepPause  atomic.Bool
	wakeFor     time.Duration
	gateMu      sync.Mutex
	gates       map[string]*sync.Mutex
	wakeMu      sync.Mutex
	wakeGates   map[string]*sync.Mutex
	groupMu     sync.Mutex
	groupGates  map[string]*sync.Mutex

	// File uploads. Hooks are append-only so another slice can register too.
	fileMu     sync.Mutex
	fileHooks  []func(context.Context, string, string)
	fileHookOn sync.Once
	diskFreeFn func(string) (uint64, error)
	uploadHold <-chan struct{}
	uploadSlot map[string]chan struct{}
	nameLock   map[string]*sync.Mutex
	uploadLog  []string

	describe         DescribeClient
	threadSum        ThreadSummarizer
	whisperURL       string
	transcribeURL    string
	transcribeHTTP   *http.Client
	transcribeMu     sync.Mutex
	transcribeByUser map[string][]time.Time
	pageActMu        sync.Mutex
	pageActRates     map[string][]time.Time
	bootFor          time.Duration
	greetMu          sync.Mutex
	greetRuns        map[string]struct{}
	probeMu          sync.Mutex
	probing          map[string]int
	probeNext        map[string]time.Time

	statusMu   sync.Mutex
	statusWant map[string]statusJob

	connectDial *connect.Dial
	oauthMu     sync.Mutex
	oauthGates  map[string]*sync.Mutex
	mcp         *connect.Pool
	doMCP       *connect.Remote
	models      *modellist.Catalog
	notify      *notify.Dispatcher
	webpush     *notify.WebPushSender
	smtp        notify.SMTPConfig

	hookMu       sync.Mutex
	hookByID     map[string][]time.Time
	hookByIP     map[string][]time.Time
	hookIPRate   int
	hookWG       sync.WaitGroup
	emailFetcher EmailInboxFetcher

	chatMu          sync.RWMutex
	chatSenders     map[string]ChatReplySender
	slackAPIBase    string
	telegramAPIBase string
	chatHTTPClient  *http.Client
	chatQMu         sync.Mutex
	chatQueues      map[string]*chatDeliveryQueue
	chatWG          sync.WaitGroup
	loopWG          sync.WaitGroup
}

// pauseSweeps stops the background approval ticker. Tests call the follow-up
// methods themselves so a tick cannot post between assertions.
func (s *Server) pauseSweeps() {
	s.sweepPause.Store(true)
}

func (s *Server) bumpApprovals() {
	s.approvalVer.Add(1)
}

func (s *Server) approvalVersion() uint64 {
	return s.approvalVer.Load()
}

// New builds a server. key is the 32-byte session key.
// client talks to the agent runtime. S03 and S04 swap that client.
func New(st *store.Store, key []byte, client runtime.Client) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{store: st, key: key, client: client, runs: run.New(ctx, st, client), cancel: cancel, base: ctx, approvalFor: approvalWaitFromEnv(), models: modellist.New()}
	s.runs.SetOpen(s.openRun)
	s.runs.SetApprovalTimeout(s.approvalFor)
	s.store.SetReplaceDone(func(userID, agentID string) {
		if s.base.Err() != nil {
			return
		}
		s.promoteAgent(s.base, userID, agentID)
	})
	s.runs.SetAfterRun(func(job run.Job, status string) {
		s.settleRoutine(job, status)
		s.settleGreetRun(job, status)
	})
	s.runs.SetAfterRun(func(job run.Job, _ string) {
		s.afterSecretRun(job)
	})
	s.runs.SetAfterRun(func(job run.Job, status string) {
		s.settleTalk(job, status)
	})
	// After settleTalk, so reply fences are stripped and delivery links appended before reading the reply.
	s.runs.SetAfterRun(func(job run.Job, status string) {
		s.settleInboundChat(job, status)
	})
	// After settleTalk, so a specialist run that just started is still open.
	s.runs.SetAfterRun(func(job run.Job, status string) {
		s.settleGrant(job, status)
	})
	s.runs.SetAfterRun(func(job run.Job, status string) {
		s.settleGroupLook(job, status)
	})
	// After settleTalk and settleInboundChat, so queued runs see settled replies
	// and enqueue outbound replies strictly after the finished run.
	s.runs.SetAfterRun(func(job run.Job, _ string) {
		clearDwell(job.RunID)
		if s.base.Err() != nil {
			return
		}
		s.promoteAgent(s.base, job.UserID, job.AgentID)
	})
	s.runs.SetOnPermission(s.denyRoutinePermission)
	s.runs.SetOnPermission(s.denyInboundChatPermission)
	s.runs.SetOnPermission(s.autoPermission)
	s.runs.SetOnPermission(s.grantPermission)
	s.runs.SetOnPermission(s.notifyPermission)
	s.notify = notify.New(st, notify.Options{
		PublicURL:       s.publicBase,
		StillActionable: s.notificationActionable,
		Logger:          s.logger(),
	})
	s.webpush = notify.NewWebPushSender(st, notify.WebPushOptions{
		PublicURL: s.publicBase,
	})
	s.notify.RegisterSender(notify.ChannelWebPush, s.webpush)
	s.notify.RegisterSender(notify.ChannelSlack, notify.NewSlackSender(st, notify.SlackOptions{
		ConnectionToken: s.notifyConnectionToken,
	}))
	s.notify.RegisterSender(notify.ChannelTelegram, notify.NewTelegramSender(st, notify.TelegramOptions{
		ConnectionToken: s.notifyConnectionToken,
	}))
	s.notify.RegisterSender(notify.ChannelEmail, notify.NewEmailSender(st, notify.EmailOptions{}))
	s.notify.Start(ctx)
	s.SetChatReplySender(store.ChatProviderSlack, &slackChatReplySender{srv: s})
	s.SetChatReplySender(store.ChatProviderTelegram, &telegramChatReplySender{srv: s})
	s.loopWG.Add(2)
	go func() {
		defer s.loopWG.Done()
		s.expireLoop()
	}()
	go func() {
		defer s.loopWG.Done()
		s.schedulerLoop()
	}()
	return s
}

// SetWakeBudget caps how long a routine waits for Wake and Probe.
// Tests use a short budget. The page still says 90 s.
func (s *Server) SetWakeBudget(d time.Duration) {
	if d <= 0 {
		return
	}
	s.mu.Lock()
	s.wakeFor = d
	s.mu.Unlock()
}

func (s *Server) wakeBudget() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wakeFor > 0 {
		return s.wakeFor
	}
	return 90 * time.Second
}

func (s *Server) withAgent(id string, fn func()) {
	s.gateMu.Lock()
	if s.gates == nil {
		s.gates = map[string]*sync.Mutex{}
	}
	mu := s.gates[id]
	if mu == nil {
		mu = &sync.Mutex{}
		s.gates[id] = mu
	}
	s.gateMu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	fn()
}

// withWake runs fn while this agent has the resume lock.
// A second resume, from another tab or a double click, waits and then
// sees the machine is no longer paused, so Wake runs once.
func (s *Server) withWake(id string, fn func()) {
	s.wakeMu.Lock()
	if s.wakeGates == nil {
		s.wakeGates = map[string]*sync.Mutex{}
	}
	mu := s.wakeGates[id]
	if mu == nil {
		mu = &sync.Mutex{}
		s.wakeGates[id] = mu
	}
	s.wakeMu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	fn()
}

// SetPublicURL sets the browser-facing base URL used for OAuth callbacks
// and notification deep links, independent of any attached machine host.
func (s *Server) SetPublicURL(raw string) {
	s.mu.Lock()
	s.publicURL = strings.TrimRight(strings.TrimSpace(raw), "/")
	s.publicURLSet = true
	s.mu.Unlock()
}

type hostBinding struct {
	kind       string
	host       host.AgentHost
	image      string
	controlURL string
}

func hostKindOf(h host.AgentHost) string {
	if mp, ok := h.(host.MetaProvider); ok {
		if k, valid := store.NormalizeHostKind(mp.HostMeta().Kind); valid && k != "" {
			return k
		}
	}
	return store.HostKindMicroVM
}

func hostMetaOf(h host.AgentHost) host.HostInfo {
	if mp, ok := h.(host.MetaProvider); ok {
		meta := mp.HostMeta()
		if meta.Kind == "" {
			meta.Kind = store.HostKindMicroVM
		}
		if meta.RegionLabel == "" {
			if meta.Kind == store.HostKindDocker {
				meta.RegionLabel = "Docker"
			} else {
				meta.RegionLabel = host.DefaultRegion
			}
		}
		return meta
	}
	return host.HostInfo{
		Kind:        store.HostKindMicroVM,
		RegionLabel: host.DefaultRegion,
		ShowPricing: true,
	}
}

// SetHost attaches a single machine host, replacing any previously attached hosts.
// image is the shared runtime image. controlURL is the https control plane
// address written into the machine. If SetPublicURL has not been called,
// publicURL defaults to controlURL. Call this before serving.
func (s *Server) SetHost(h host.AgentHost, image, controlURL string) {
	s.mu.Lock()
	img := strings.TrimSpace(image)
	ctrl := strings.TrimRight(strings.TrimSpace(controlURL), "/")
	s.machine = h
	s.image = img
	s.controlURL = ctrl
	if h == nil {
		s.defaultHost = ""
		s.hosts = nil
	} else {
		kind := hostKindOf(h)
		s.defaultHost = kind
		s.hosts = map[string]hostBinding{
			kind: {kind: kind, host: h, image: img, controlURL: ctrl},
		}
	}
	if !s.publicURLSet {
		s.publicURL = ctrl
	}
	s.mu.Unlock()
}

// AddHost registers an additional machine host backend ("microvm" or "docker")
// without replacing other attached backends. The first attached host becomes
// the default unless SetDefaultHostKind is called.
func (s *Server) AddHost(h host.AgentHost, image, controlURL string) {
	if h == nil {
		return
	}
	s.mu.Lock()
	img := strings.TrimSpace(image)
	ctrl := strings.TrimRight(strings.TrimSpace(controlURL), "/")
	kind := hostKindOf(h)
	if s.hosts == nil {
		s.hosts = map[string]hostBinding{}
	}
	s.hosts[kind] = hostBinding{kind: kind, host: h, image: img, controlURL: ctrl}
	if s.machine == nil || s.defaultHost == "" || s.defaultHost == kind {
		s.machine = h
		s.image = img
		s.controlURL = ctrl
		s.defaultHost = kind
	}
	if !s.publicURLSet && (s.publicURL == "" || kind == store.HostKindMicroVM) {
		s.publicURL = ctrl
	}
	s.mu.Unlock()
}

// SetDefaultHostKind selects which attached backend is the default for new
// agents when a caller does not specify one.
func (s *Server) SetDefaultHostKind(rawKind string) {
	kind, ok := store.NormalizeHostKind(rawKind)
	if !ok || kind == "" {
		return
	}
	s.mu.Lock()
	if b, found := s.hosts[kind]; found && b.host != nil {
		s.defaultHost = kind
		s.machine = b.host
		s.image = b.image
		s.controlURL = b.controlURL
	}
	s.mu.Unlock()
}

// SetTrustedProxies uses X-Forwarded-For only when the connection comes from one of these networks.
// An empty list keeps the connection address, which is the default.
func (s *Server) SetTrustedProxies(nets []*net.IPNet) {
	s.mu.Lock()
	s.trusted = nets
	s.mu.Unlock()
}

// SetDevEcho allows the local echo runtime. It is off unless the process
// was started with CASTBOT_DEV_ECHO=1.
func (s *Server) SetDevEcho(on bool) {
	s.mu.Lock()
	s.devEcho = on
	s.mu.Unlock()
}

func (s *Server) devEchoOn() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.devEcho
}

// SetExplicitRuntime marks the attached client as CASTBOT_RUNTIME_URL.
// That client is used when an agent has no machine. The echo flag is separate.
func (s *Server) SetExplicitRuntime(on bool) {
	s.mu.Lock()
	s.explicitRuntime = on
	s.mu.Unlock()
}

func (s *Server) hostConfig() (host.AgentHost, string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.machine, s.image, s.controlURL
}

func (s *Server) hostConfigFor(rawKind string) (host.AgentHost, string, string) {
	kind, ok := store.NormalizeHostKind(rawKind)
	if !ok {
		return nil, "", ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if kind == "" {
		return s.machine, s.image, s.controlURL
	}
	if b, found := s.hosts[kind]; found && b.host != nil {
		return b.host, b.image, b.controlURL
	}
	return nil, "", ""
}

func (s *Server) hostConfigForAgent(agent store.Agent) (host.AgentHost, string, string) {
	return s.hostConfigFor(agent.HostKind)
}

func (s *Server) hostConfigForVM(agent store.Agent, vm store.VM) (host.AgentHost, string, string) {
	if vm.HostKind != "" {
		return s.hostConfigFor(vm.HostKind)
	}
	return s.hostConfigFor(agent.HostKind)
}

func (s *Server) hostConfigForAgentID(ctx context.Context, userID, agentID string) (host.AgentHost, string, string) {
	if vm, err := s.store.LiveVM(ctx, userID, agentID); err == nil && vm.HostKind != "" {
		return s.hostConfigFor(vm.HostKind)
	}
	if agent, err := s.store.GetAgent(ctx, userID, agentID); err == nil && agent.HostKind != "" {
		return s.hostConfigFor(agent.HostKind)
	}
	return s.hostConfig()
}

func (s *Server) defaultHostKind() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.defaultHost != "" {
		return s.defaultHost
	}
	if s.machine != nil {
		return hostKindOf(s.machine)
	}
	return store.HostKindMicroVM
}

func (s *Server) agentHostKind(agent store.Agent, vm *store.VM) string {
	if vm != nil && vm.HostKind != "" {
		return vm.HostKind
	}
	if agent.HostKind != "" {
		return agent.HostKind
	}
	return s.defaultHostKind()
}

func (s *Server) allHosts() []hostBinding {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.hosts) == 0 {
		if s.machine == nil {
			return nil
		}
		return []hostBinding{{kind: hostKindOf(s.machine), host: s.machine, image: s.image, controlURL: s.controlURL}}
	}
	out := make([]hostBinding, 0, len(s.hosts))
	for _, kind := range []string{store.HostKindMicroVM, store.HostKindDocker} {
		if b, ok := s.hosts[kind]; ok && b.host != nil {
			out = append(out, b)
		}
	}
	return out
}

func (s *Server) availableHosts() []hostBinding {
	all := s.allHosts()
	out := make([]hostBinding, 0, len(all))
	for _, b := range all {
		if b.host != nil && b.image != "" && b.controlURL != "" {
			out = append(out, b)
		}
	}
	return out
}

func (s *Server) hasAnyHost() bool {
	return len(s.allHosts()) > 0
}

func (s *Server) hasConfiguredHost() bool {
	return len(s.availableHosts()) > 0
}

func (s *Server) hasHostKind(rawKind string) bool {
	h, img, ctrl := s.hostConfigFor(rawKind)
	return h != nil && img != "" && ctrl != ""
}

func (s *Server) hasMultipleHosts() bool {
	return len(s.availableHosts()) > 1
}

func (s *Server) hostMeta() host.HostInfo {
	return s.hostMetaFor("")
}

func (s *Server) hostMetaFor(rawKind string) host.HostInfo {
	kind, ok := store.NormalizeHostKind(rawKind)
	if !ok {
		return host.HostInfo{Kind: store.HostKindMicroVM, RegionLabel: host.DefaultRegion, ShowPricing: true}
	}
	if kind == "" {
		s.mu.Lock()
		h := s.machine
		s.mu.Unlock()
		return hostMetaOf(h)
	}
	if h, _, _ := s.hostConfigFor(kind); h != nil {
		return hostMetaOf(h)
	}
	if kind == store.HostKindDocker {
		return host.HostInfo{
			Kind:             store.HostKindDocker,
			RegionLabel:      "Docker",
			ShowPricing:      false,
			FlexibleSizing:   true,
			CanResizeInPlace: true,
		}
	}
	return host.HostInfo{
		Kind:        store.HostKindMicroVM,
		RegionLabel: host.DefaultRegion,
		ShowPricing: true,
	}
}

func (s *Server) refreshCopy() string {
	return s.refreshCopyFor("")
}

func (s *Server) refreshCopyFor(kind string) string {
	if s.hostMetaFor(kind).Kind == store.HostKindDocker {
		return "Checks the container with Docker. This does not wake it."
	}
	return refreshChecked
}

func (s *Server) machineStateCopy() string {
	return s.machineStateCopyFor("")
}

func (s *Server) machineStateCopyFor(kind string) string {
	if s.hostMetaFor(kind).Kind == store.HostKindDocker {
		return "State from Docker. Checking it does not wake the machine."
	}
	return "State from the cloud API. Checking it does not wake the machine."
}

func (s *Server) supportsBrowser(size string) bool {
	return s.supportsBrowserFor("", size)
}

func (s *Server) supportsBrowserFor(kind, size string) bool {
	return host.SupportsBrowserFor(size, s.hostMetaFor(kind).HostMemoryMiB)
}

func (s *Server) supportsDesktop(size string) bool {
	return s.supportsDesktopFor("", size)
}

func (s *Server) supportsDesktopFor(kind, size string) bool {
	return host.SupportsDesktopFor(size, s.hostMetaFor(kind).HostMemoryMiB)
}

func (s *Server) isBrowserOnly(size string) bool {
	return s.isBrowserOnlyFor("", size)
}

func (s *Server) isBrowserOnlyFor(kind, size string) bool {
	return s.supportsBrowserFor(kind, size) && !s.supportsDesktopFor(kind, size)
}

func (s *Server) defaultNewAgentSize() string {
	return s.defaultNewAgentSizeFor("")
}

func (s *Server) defaultNewAgentSizeFor(kind string) string {
	if s.hostMetaFor(kind).FlexibleSizing {
		return host.UnlimitedSize
	}
	return createSize
}

func (s *Server) publicBase() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.publicURL != "" {
		return s.publicURL
	}
	if s.publicURLSet {
		return ""
	}
	return s.controlURL
}

// Close cancels run goroutines and waits until they record an outcome.
func (s *Server) Close() {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	if s.notify != nil {
		s.notify.Stop()
	}
	done := make(chan struct{})
	go func() {
		s.loopWG.Wait()
		s.prov.Wait()
		s.reloadWG.Wait()
		s.hookWG.Wait()
		s.chatWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
	if s.runs != nil {
		s.runs.Wait(3 * time.Second)
	}
}

// SetRetryBudget shortens how long a run waits on a refused runtime.
func (s *Server) SetRetryBudget(d time.Duration) {
	if s.runs != nil {
		s.runs.SetBudget(d)
	}
}

// SetRunLimit caps how long one reply may run.
func (s *Server) SetRunLimit(d time.Duration) {
	if s.runs != nil {
		s.runs.SetRunLimit(d)
	}
}

// SetClient points later runs at a different runtime.
func (s *Server) SetClient(c runtime.Client) {
	s.mu.Lock()
	s.client = c
	s.mu.Unlock()
	if s.runs != nil {
		s.runs.SetClient(c)
	}
}

// SetKeepalive changes how often the event stream writes a comment.
func (s *Server) SetKeepalive(d time.Duration) {
	s.ka = d
}

func (s *Server) keepaliveEvery() time.Duration {
	if s.ka > 0 {
		return s.ka
	}
	return 15 * time.Second
}

// Handler is the application router with security headers.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /hooks/r/{token}", s.postRoutineWebhook)
	mux.HandleFunc("POST /hooks/email/{token}", s.postEmailTrigger)
	mux.HandleFunc("POST /hooks/slack/{routeKey}", s.postSlackWebhook)
	mux.HandleFunc("POST /hooks/telegram/{routeKey}", s.postTelegramWebhook)
	mux.HandleFunc("GET /p/{token}", s.hostedPage)
	mux.HandleFunc("POST /p/{token}/share", s.hostedShare)
	mux.HandleFunc("POST /p/{token}/delete", s.hostedDelete)
	mux.HandleFunc("GET /pages/{token}", s.appPage)
	mux.HandleFunc("POST /pages/{token}/share", s.appPageShare)
	mux.HandleFunc("POST /pages/{token}/delete", s.appPageDelete)
	mux.HandleFunc("POST /pages/{token}/action/{actionId}", s.appPageAction)
	mux.HandleFunc("GET /pages", s.pageLibrary)
	mux.HandleFunc("GET /login", s.loginGet)
	mux.HandleFunc("POST /login", s.loginPost)
	mux.HandleFunc("GET /login/code", s.codeGet)
	mux.HandleFunc("POST /login/code", s.codePost)
	mux.HandleFunc("GET /login/forgot", s.forgotGet)
	mux.HandleFunc("POST /login/forgot", s.forgotPost)
	mux.HandleFunc("POST /logout", s.logout)

	mux.HandleFunc("GET /", s.home)
	mux.HandleFunc("GET /docs", s.docsHome)
	mux.HandleFunc("GET /docs/search", s.docsSearch)
	mux.HandleFunc("GET /docs/{slug...}", s.docsShow)
	mux.HandleFunc("GET /settings", s.settings)
	mux.HandleFunc("GET /settings/update", s.updatePage)
	mux.HandleFunc("POST /settings/update", s.saveUpdateMode)
	mux.HandleFunc("POST /settings/update/check", s.checkUpdate)
	mux.HandleFunc("POST /settings/update/apply", s.applyUpdate)
	mux.HandleFunc("GET /settings/update/ready", s.updateReady)
	mux.HandleFunc("POST /settings/account", s.saveName)
	mux.HandleFunc("POST /settings/invites", s.createInvite)
	mux.HandleFunc("POST /settings/invites/{id}/revoke", s.revokeInvite)
	mux.HandleFunc("GET /settings/people/{id}", s.personShow)
	mux.HandleFunc("POST /settings/people/{id}/role", s.personRole)
	mux.HandleFunc("POST /settings/people/{id}/access", s.personAccess)
	mux.HandleFunc("POST /settings/people/{id}/reinvite", s.personReinvite)
	mux.HandleFunc("POST /settings/people/{id}/remove", s.personRemove)
	mux.HandleFunc("GET /invite/{token}", s.inviteGet)
	mux.HandleFunc("POST /invite/{token}", s.invitePost)
	mux.HandleFunc("GET /groups/new", s.groupNew)
	mux.HandleFunc("POST /groups", s.groupCreate)
	mux.HandleFunc("GET /groups/{id}", s.groupShow)
	mux.HandleFunc("GET /groups/{id}/edit", s.groupEdit)
	mux.HandleFunc("POST /groups/{id}/edit", s.groupEditSave)
	mux.HandleFunc("GET /groups/{id}/delete", s.groupDelete)
	mux.HandleFunc("POST /groups/{id}/delete", s.groupDeleteSave)
	mux.HandleFunc("POST /groups/{id}/pin", s.groupPin)
	mux.HandleFunc("POST /groups/{id}/section", s.groupSection)
	mux.HandleFunc("GET /groups/{id}/feed", s.groupFeed)
	mux.HandleFunc("POST /groups/{id}/messages", s.groupPost)
	mux.HandleFunc("POST /groups/{id}/emoji-reply", s.groupEmojiReply)
	mux.HandleFunc("POST /groups/{id}/transcribe", s.postGroupTranscribe)
	mux.HandleFunc("POST /sections/{id}/fold", s.sectionFold)
	mux.HandleFunc("POST /settings/appearance", s.saveTheme)
	mux.HandleFunc("POST /settings/budget", s.saveAccountBudget)
	mux.HandleFunc("POST /settings/budget/agent", s.saveAgentBudget)
	mux.HandleFunc("POST /settings/model-fallbacks", s.saveAccountFallbacks)
	mux.HandleFunc("GET /settings/password", s.passwordForm)
	mux.HandleFunc("POST /settings/password", s.savePassword)
	mux.HandleFunc("GET /settings/email", s.stubEmail)
	mux.HandleFunc("GET /settings/two-factor", s.twoFactor)
	mux.HandleFunc("POST /settings/two-factor/start", s.twoFactorStart)
	mux.HandleFunc("POST /settings/two-factor/confirm", s.twoFactorConfirm)
	mux.HandleFunc("GET /settings/keys", s.stubKeys)
	mux.HandleFunc("POST /settings/connections/{id}/oauth/start", s.connectionOAuthStart)
	mux.HandleFunc("GET /settings/connections/oauth/callback", s.connectionOAuthCallback)
	mux.HandleFunc("GET /settings/connections", s.connectionsList)
	mux.HandleFunc("POST /settings/connections/routes", s.chatRouteCreate)
	mux.HandleFunc("POST /settings/connections/routes/{id}/toggle", s.chatRouteToggle)
	mux.HandleFunc("POST /settings/connections/routes/{id}/update", s.chatRouteUpdate)
	mux.HandleFunc("POST /settings/connections/routes/{id}/delete", s.chatRouteDelete)
	mux.HandleFunc("POST /settings/connections/routes/{id}/telegram-webhook", s.chatRouteTelegramWebhook)
	mux.HandleFunc("POST /settings/connections/custom", s.customMCPCreate)
	mux.HandleFunc("GET /settings/connections/custom/{slug}", s.customMCPShow)
	mux.HandleFunc("POST /settings/connections/custom/{slug}/save", s.customMCPSave)
	mux.HandleFunc("POST /settings/connections/custom/{slug}/discover", s.customMCPDiscover)
	mux.HandleFunc("POST /settings/connections/custom/{slug}/disconnect", s.customMCPDisconnect)
	mux.HandleFunc("POST /settings/connections/custom/{slug}/delete", s.customMCPDelete)
	mux.HandleFunc("GET /settings/connections/{id}", s.connectionShow)
	mux.HandleFunc("POST /settings/connections/{id}", s.connectionSave)
	mux.HandleFunc("POST /settings/connections/{id}/disconnect", s.connectionDisconnect)
	mux.HandleFunc("GET /settings/secrets", s.vaultList)
	mux.HandleFunc("GET /settings/secrets/new", s.vaultNew)
	mux.HandleFunc("POST /settings/secrets", s.vaultCreate)
	mux.HandleFunc("GET /settings/secrets/keys/{slot}", s.vaultKeyNew)
	mux.HandleFunc("POST /settings/secrets/keys/{slot}", s.vaultKeyCreate)
	mux.HandleFunc("GET /settings/secrets/item/{id}", s.vaultDetail)
	mux.HandleFunc("GET /settings/secrets/item/{id}/live", s.vaultLive)
	mux.HandleFunc("GET /settings/secrets/item/{id}/replace", s.vaultReplaceForm)
	mux.HandleFunc("POST /settings/secrets/item/{id}/replace", s.vaultReplace)
	mux.HandleFunc("GET /settings/secrets/item/{id}/delete", s.vaultDeleteForm)
	mux.HandleFunc("POST /settings/secrets/item/{id}/delete", s.vaultDelete)
	mux.HandleFunc("POST /settings/secrets/item/{id}/reload/{agent}", s.vaultReloadAgent)
	mux.HandleFunc("POST /settings/secrets/item/{id}/grant", s.vaultGrantAgents)
	mux.HandleFunc("POST /settings/secrets/item/{id}/move", s.vaultMove)
	mux.HandleFunc("POST /settings/secrets/item/{id}/commands", s.vaultCommands)
	mux.HandleFunc("GET /settings/sessions", s.sessionsConfirm)
	mux.HandleFunc("POST /settings/sessions", s.sessionsEnd)
	mux.HandleFunc("GET /settings/notifications", s.notificationsShow)
	mux.HandleFunc("POST /settings/notifications/prefs", s.notificationsSavePrefs)
	mux.HandleFunc("POST /settings/notifications/push/remove", s.notificationsRemovePush)
	mux.HandleFunc("POST /settings/notifications/channels/slack", s.notificationsSaveSlack)
	mux.HandleFunc("POST /settings/notifications/channels/telegram", s.notificationsSaveTelegram)
	mux.HandleFunc("POST /settings/notifications/channels/email", s.notificationsSaveEmail)
	mux.HandleFunc("POST /settings/notifications/channels/{id}/delete", s.notificationsDeleteChannel)
	mux.HandleFunc("POST /settings/notifications/test", s.notificationsSendTest)
	mux.HandleFunc("GET /settings/notifications/vapid-key", s.vapidKey)
	mux.HandleFunc("POST /settings/notifications/push/subscribe", s.pushSubscribe)
	mux.HandleFunc("POST /settings/notifications/push/unsubscribe", s.pushUnsubscribe)

	mux.HandleFunc("GET /models/{provider}", s.providerModels)
	mux.HandleFunc("GET /model-picker", s.modelPicker)
	mux.HandleFunc("GET /new-agent", s.newAgent)
	mux.HandleFunc("POST /new-agent", s.createAgent)
	mux.HandleFunc("POST /new-agent/describe", s.describeAgent)
	mux.HandleFunc("POST /new-agent/template", s.applyTemplate)
	mux.HandleFunc("POST /new-agent/edit", s.editCreate)
	mux.HandleFunc("POST /new-agent/save", s.saveCreate)
	mux.HandleFunc("POST /new-agent/cancel", s.cancelCreate)
	mux.HandleFunc("POST /new-agent/reset", s.resetCreate)
	mux.HandleFunc("POST /new-agent/create", s.confirmCreate)
	mux.HandleFunc("GET /new-agent/drafts/{id}", s.createDraft)
	mux.HandleFunc("POST /new-agent/import", s.importNew)
	mux.HandleFunc("GET /approvals/live", s.approvalsLive)
	mux.HandleFunc("GET /approvals", s.redirectLegacy)
	mux.HandleFunc("GET /routines", s.redirectLegacy)
	mux.HandleFunc("GET /files", s.redirectLegacy)
	mux.HandleFunc("GET /usage", s.redirectLegacy)

	mux.HandleFunc("GET /agents/{id}", s.chat)
	mux.HandleFunc("GET /agents/{id}/feed", s.chatFeed)
	mux.HandleFunc("GET /agents/{id}/threads/{thread}/save", s.saveThreadPage)
	mux.HandleFunc("POST /agents/{id}/threads/{thread}/save-skill", s.saveThreadSkill)
	mux.HandleFunc("POST /agents/{id}/transcribe", s.postAgentTranscribe)
	mux.HandleFunc("GET /agents/{id}/edit", s.editAgent)
	mux.HandleFunc("POST /agents/{id}/edit", s.saveAgent)
	mux.HandleFunc("POST /agents/{id}/import", s.importAgent)
	mux.HandleFunc("GET /agents/{id}/avatar", s.agentAvatar)
	mux.HandleFunc("POST /agents/{id}/share", s.shareAgent)
	mux.HandleFunc("POST /agents/{id}/pin", s.pinShared)
	mux.HandleFunc("POST /agents/{id}/section", s.sectionShared)
	mux.HandleFunc("GET /agents/{id}/desktop/live", s.desktopLive)
	mux.HandleFunc("POST /agents/{id}/desktop/control", s.desktopControl)
	mux.HandleFunc("POST /agents/{id}/desktop/vision", s.desktopVision)
	mux.HandleFunc("POST /api/castlet/agents/{id}/desktop/handback", s.desktopHandback)
	mux.HandleFunc("GET /agents/{id}/machine", s.redirectAgentPanel)
	mux.HandleFunc("GET /agents/{id}/machine/card", s.machineCard)
	mux.HandleFunc("GET /agents/{id}/machine/sync", s.machineSync)
	mux.HandleFunc("GET /agents/{id}/machine/history", s.machineHistory)
	mux.HandleFunc("POST /agents/{id}/machine/refresh", s.refreshMachinePanel)
	mux.HandleFunc("GET /agents/{id}/machine/replace", s.confirmReplace)
	mux.HandleFunc("POST /agents/{id}/machine/replace", s.postReplace)
	mux.HandleFunc("GET /agents/{id}/machine/resize", s.confirmResize)
	mux.HandleFunc("POST /agents/{id}/machine/resize", s.postResize)
	mux.HandleFunc("GET /agents/{id}/machine/rollback", s.confirmRollback)
	mux.HandleFunc("POST /agents/{id}/machine/rollback", s.postRollback)
	mux.HandleFunc("GET /agents/{id}/routines", s.redirectAgentPanel)
	mux.HandleFunc("GET /agents/{id}/routines/preview", s.routinePreview)
	mux.HandleFunc("POST /agents/{id}/routines", s.saveRoutine)
	mux.HandleFunc("POST /agents/{id}/routines/{routine}/toggle", s.toggleRoutine)
	mux.HandleFunc("POST /agents/{id}/routines/{routine}/run", s.runRoutine)
	mux.HandleFunc("POST /agents/{id}/routines/{routine}/delete", s.deleteRoutine)
	mux.HandleFunc("POST /agents/{id}/routines/{routine}/webhook/rotate", s.rotateRoutineWebhook)
	mux.HandleFunc("POST /agents/{id}/routines/{routine}/webhook/config", s.configRoutineWebhook)
	mux.HandleFunc("POST /agents/{id}/routines/{routine}/webhook/revoke", s.revokeRoutineWebhook)
	mux.HandleFunc("POST /agents/{id}/routines/{routine}/email/rotate", s.rotateRoutineEmailTrigger)
	mux.HandleFunc("POST /agents/{id}/routines/{routine}/email/config", s.configRoutineEmailTrigger)
	mux.HandleFunc("POST /agents/{id}/routines/{routine}/email/revoke", s.revokeRoutineEmailTrigger)
	mux.HandleFunc("GET /agents/{id}/files", s.redirectAgentPanel)
	mux.HandleFunc("GET /agents/{id}/memory", s.redirectAgentPanel)
	mux.HandleFunc("POST /agents/{id}/memory/files", s.saveMemoryFile)
	mux.HandleFunc("POST /agents/{id}/memory/files/delete", s.deleteMemoryFile)
	mux.HandleFunc("POST /agents/{id}/memory/knowledge", s.saveWorkspaceKnowledge)
	mux.HandleFunc("POST /agents/{id}/memory/knowledge/delete", s.deleteWorkspaceKnowledge)
	mux.HandleFunc("GET /agents/{id}/workspace", s.notFound)
	mux.HandleFunc("GET /agents/{id}/workspace/{path...}", s.notFound)
	mux.HandleFunc("POST /agents/{id}/uploads", s.postUpload)
	mux.HandleFunc("GET /agents/{id}/files/{fileID}/download", s.downloadFile)
	mux.HandleFunc("GET /agents/{id}/files/{fileID}/preview", s.previewFile)
	mux.HandleFunc("GET /agents/{id}/files/archive", s.downloadArchive)
	mux.HandleFunc("GET /search", s.search)
	mux.HandleFunc("POST /agents/{id}", s.updateAgent)
	mux.HandleFunc("POST /agents/{id}/machine", s.provisionMachine)
	mux.HandleFunc("POST /agents/{id}/machine/pause", s.pauseMachine)
	mux.HandleFunc("POST /agents/{id}/machine/wake", s.wakeMachine)
	mux.HandleFunc("POST /agents/{id}/resume", s.resumeChat)
	mux.HandleFunc("POST /agents/{id}/machine/delete", s.deleteMachine)
	mux.HandleFunc("POST /agents/{id}/delete", s.deleteAgent)
	mux.HandleFunc("GET /agents/{id}/boot", s.bootFragment)
	mux.HandleFunc("POST /agents/{id}/boot/retry", s.retryBoot)
	mux.HandleFunc("GET /agents/{id}/roster", s.agentRoster)
	mux.HandleFunc("POST /agents/{id}/handoff", s.postHandoff)
	mux.HandleFunc("POST /agents/{id}/messages", s.postMessage)
	mux.HandleFunc("POST /agents/{id}/emoji-reply", s.postEmojiReply)
	mux.HandleFunc("POST /agents/{id}/cli", s.exportCLI)
	mux.HandleFunc("POST /agents/{id}/cli/{token}/revoke", s.revokeCLI)
	mux.HandleFunc("GET /api/castlet/agents/{id}/cli-tokens", s.machineCLITokens)
	mux.HandleFunc("POST /api/castlet/agents/{id}/cli-used", s.machineCLIUsed)
	mux.HandleFunc("POST /api/castlet/agents/{id}/journal", s.machineJournal)
	mux.HandleFunc("GET /agents/{id}/bundle", s.ownerBundle)
	mux.HandleFunc("GET /agents/{id}/secrets", s.ownerSecrets)
	mux.HandleFunc("POST /agents/{id}/secrets/grant", s.vaultGrant)
	mux.HandleFunc("POST /agents/{id}/secrets/revoke", s.vaultRevoke)
	mux.HandleFunc("POST /agents/{id}/secret-requests/{req}/submit", s.submitSecret)
	mux.HandleFunc("POST /agents/{id}/secret-requests/{req}/decline", s.declineSecret)
	mux.HandleFunc("POST /agents/{id}/secret-deletes/{req}/approve", s.approveSecretDelete)
	mux.HandleFunc("POST /agents/{id}/secret-deletes/{req}/deny", s.denySecretDelete)
	mux.HandleFunc("POST /agents/{id}/connect-approvals/{approval}/approve", s.approveConnectCard)
	mux.HandleFunc("POST /agents/{id}/connect-approvals/{approval}/deny", s.denyConnectCard)
	mux.HandleFunc("POST /agents/{id}/connect-approvals/{approval}/always", s.alwaysApproveConnect)
	mux.HandleFunc("POST /agents/{id}/connections/{connection}/revoke", s.revokeConnection)
	mux.HandleFunc("GET /api/castlet/agents/{id}/egress", s.machineEgressStatus)
	mux.HandleFunc("POST /api/castlet/agents/{id}/egress/http", s.machineEgressHTTP)
	mux.HandleFunc("POST /api/castlet/agents/{id}/egress/git", s.machineEgressGit)
	mux.HandleFunc("POST /api/castlet/agents/{id}/egress/mcp", s.machineEgressMCP)
	mux.HandleFunc("POST /api/castlet/agents/{id}/egress/secret-request", s.machineSecretRequest)
	mux.HandleFunc("POST /api/castlet/agents/{id}/handoff", s.machineHandoff)
	mux.HandleFunc("POST /api/castlet/agents/{id}/agents", s.machineAgents)
	mux.HandleFunc("POST /api/castlet/agents/{id}/bootstrap", s.bootstrap)
	mux.HandleFunc("GET /api/castlet/agents/{id}/bundle", s.machineBundle)
	mux.HandleFunc("GET /api/castlet/agents/{id}/secrets", s.machineSecrets)
	mux.HandleFunc("GET /api/castlet/agents/{id}/model/{path...}", s.machineModel)
	mux.HandleFunc("POST /api/castlet/agents/{id}/model/{path...}", s.machineModel)
	mux.HandleFunc("GET /runs/{id}/events", s.runEvents)
	mux.HandleFunc("GET /runs/{id}", s.getRun)
	mux.HandleFunc("POST /runs/{id}/retry", s.retryRun)
	mux.HandleFunc("POST /runs/{id}/stop", s.stopRun)
	mux.HandleFunc("POST /runs/{id}/approvals/{approval}/approve", s.approveRun)
	mux.HandleFunc("POST /runs/{id}/approvals/{approval}/deny", s.denyRun)
	mux.HandleFunc("POST /runs/{id}/approvals/{approval}/always", s.alwaysApproveRun)
	mux.HandleFunc("GET /approvals/{id}", s.getApproval)
	mux.HandleFunc("GET /connect-approvals/{id}", s.getConnectApproval)
	mux.HandleFunc("GET /secret-requests/{id}", s.getSecretRequest)
	mux.HandleFunc("GET /agents", s.listAgents)

	mux.HandleFunc("GET /sections", s.listSections)
	mux.HandleFunc("POST /sections", s.createSection)
	mux.HandleFunc("GET /sections/{id}", s.getSection)
	mux.HandleFunc("POST /sections/{id}", s.updateSection)
	mux.HandleFunc("POST /sections/{id}/delete", s.deleteSection)

	mux.HandleFunc("GET /threads", s.listThreads)
	mux.HandleFunc("POST /threads", s.createThread)
	mux.HandleFunc("GET /threads/{id}", s.getThread)
	mux.HandleFunc("POST /threads/{id}", s.updateThread)
	mux.HandleFunc("POST /threads/{id}/delete", s.deleteThread)
	mux.HandleFunc("GET /threads/{id}/messages", s.listMessages)

	mux.HandleFunc("GET /messages/{id}", s.getMessage)
	mux.HandleFunc("POST /messages/{id}", s.updateMessage)
	mux.HandleFunc("POST /messages/{id}/delete", s.deleteMessage)

	mux.HandleFunc("GET /manifest.webmanifest", s.serveManifest)
	mux.HandleFunc("GET /sw.js", s.serveServiceWorker)
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("GET /static/", http.StripPrefix("/static/", staticHandler()))
	return s.logRequests(s.gzipResponses(s.wrap(mux)))
}

// CastletHandler serves only /api/castlet/* routes for the internal container
// TLS listener. Every other path, including path-traversal attempts, returns 404.
func (s *Server) CastletHandler() http.Handler {
	base := s.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if !strings.HasPrefix(p, "/api/castlet/") || p != path.Clean(p) {
			http.NotFound(w, r)
			return
		}
		if raw := r.URL.RawPath; raw != "" {
			lower := strings.ToLower(raw)
			if !strings.HasPrefix(raw, "/api/castlet/") ||
				strings.Contains(lower, "..") ||
				strings.Contains(lower, "%2e") ||
				strings.Contains(lower, "%2f") ||
				strings.Contains(raw, "//") {
				http.NotFound(w, r)
				return
			}
		}
		base.ServeHTTP(w, r)
	})
}

func postLimit(path string) int64 {
	switch {
	case path == "/new-agent/import" || strings.HasSuffix(path, "/import"):
		return 5 << 20
	case strings.HasSuffix(path, "/transcribe"):
		return 4 << 20
	case path == "/new-agent" || strings.HasSuffix(path, "/edit"):
		return 2 << 20
	default:
		return 1 << 20
	}
}

func (s *Server) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", csp)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		// Static files, inbound webhooks, and castlet bearer-token APIs do not use browser sessions or CSRF.
		// Webhook handlers read raw body bytes directly for HMAC verification.
		if staticRequest(r.URL.Path) || hookRequest(r.URL.Path) || strings.HasPrefix(r.URL.Path, "/api/castlet/") {
			next.ServeHTTP(w, r)
			return
		}
		st := s.loadState(w, r)
		r = r.WithContext(context.WithValue(r.Context(), stateKey, st))
		// castlet calls these with a bearer token, not a browser form.
		if r.Method == http.MethodPost && !strings.HasPrefix(r.URL.Path, "/api/castlet/") {
			// The upload route streams the body itself. A form parse would
			// buffer it and the default post limit would cut it off at 1 MiB.
			if !isUploadPost(r.URL.Path) {
				r.Body = http.MaxBytesReader(w, r.Body, postLimit(r.URL.Path))
				var err error
				if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
					err = r.ParseMultipartForm(8 << 20)
				} else {
					err = r.ParseForm()
				}
				if err != nil {
					http.Error(w, "Bad request", http.StatusBadRequest)
					return
				}
			}
			if !sameOrigin(r) {
				s.render(w, http.StatusForbidden, "auth", finish(page{
					Page: "auth", Title: "Request blocked", Theme: "dark",
					Banner: true, BannerLead: "That request was blocked.", BannerRest: "Reload the page and try again.",
					BannerIcon: "warn",
				}))
				return
			}
			if isUploadPost(r.URL.Path) {
				if !uploadCSRF(r, st.CSRF) {
					s.render(w, http.StatusForbidden, "auth", finish(page{
						Page: "auth", Title: "Form expired", Theme: "dark",
						Banner: true, BannerLead: "That form expired.", BannerRest: "Reload the page and try again.",
						BannerIcon: "warn",
					}))
					return
				}
			} else if !csrfOK(r, st.CSRF) {
				s.render(w, http.StatusForbidden, "auth", finish(page{
					Page: "auth", Title: "Form expired", Theme: "dark",
					Banner: true, BannerLead: "The form expired.", BannerRest: "Reload the page and try again.",
					BannerIcon: "warn",
				}))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func hookRequest(path string) bool {
	return strings.HasPrefix(path, "/hooks/")
}

func (s *Server) loadState(w http.ResponseWriter, r *http.Request) requestState {
	st := requestState{}
	if hookRequest(r.URL.Path) {
		return st
	}
	if c, err := r.Cookie(cookieSession); err == nil {
		if id, ok := openSeal("session", c.Value, s.key); ok {
			sess, user, err := s.store.GetSessionWithUser(r.Context(), id)
			if err == nil && !user.Disabled {
				st.Session = &sess
				st.User = &user
				st.CSRF = sess.CSRF
			}
		}
	}
	if st.User == nil {
		// A public page has no form. Skip the anonymous CSRF cookie so opening
		// a link does not write a cookie for a signed-out visitor.
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/p/") {
			return st
		}
		st.CSRF = s.ensureCSRF(w, r)
	}
	return st
}

func from(r *http.Request) requestState {
	st, _ := r.Context().Value(stateKey).(requestState)
	return st
}

func (s *Server) requireUser(w http.ResponseWriter, r *http.Request) (store.User, store.Session, bool) {
	st := from(r)
	if st.User == nil || st.Session == nil {
		if r.Header.Get("HX-Request") == "true" {
			w.Header().Set("HX-Redirect", "/login")
			w.WriteHeader(http.StatusUnauthorized)
			return store.User{}, store.Session{}, false
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return store.User{}, store.Session{}, false
	}
	user := *st.User
	// An owner opening a member's bot uses that member's rows, so the full
	// panel can read the machine, secrets, and chat. The session user stays
	// on the request for the sidebar.
	if user.Role == "owner" {
		if id := r.PathValue("id"); id != "" && strings.Contains(r.URL.Path, "/agents/") && !strings.HasPrefix(r.URL.Path, "/api/") {
			if acct, ok := s.store.StewardOwnerForAgent(r.Context(), user, id); ok {
				user = acct
			}
		}
	}
	return user, *st.Session, true
}

func sameOrigin(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	if site == "cross-site" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" || origin == "null" {
		if origin == "null" {
			return site == "same-origin" || site == "none"
		}
		return site == "" || site == "same-origin" || site == "none"
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// uploadCSRF checks only the header. Parsing the body would buffer the upload.
func uploadCSRF(r *http.Request, want string) bool {
	hdr := r.Header.Get("X-CSRF-Token")
	if want == "" || hdr == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(hdr), []byte(want)) == 1
}

func csrfOK(r *http.Request, want string) bool {
	if want == "" {
		return false
	}
	form := r.FormValue("csrf")
	hdr := r.Header.Get("X-CSRF-Token")
	ok := false
	if form != "" && subtle.ConstantTimeCompare([]byte(form), []byte(want)) == 1 {
		ok = true
	}
	if hdr != "" && subtle.ConstantTimeCompare([]byte(hdr), []byte(want)) == 1 {
		ok = true
	}
	return ok
}

func (s *Server) ensureCSRF(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(cookieCSRF); err == nil && len(c.Value) >= 32 {
		return c.Value
	}
	tok, err := randomToken()
	if err != nil {
		return ""
	}
	s.setCookie(w, cookieCSRF, tok, "/", 24*3600)
	return tok
}

func cookieSameSite(name string) http.SameSite {
	if name == cookieSession {
		return http.SameSiteLaxMode
	}
	return http.SameSiteStrictMode
}

func (s *Server) setCookie(w http.ResponseWriter, name, value, path string, maxAge int) {
	c := &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     path,
		Secure:   true,
		HttpOnly: true,
		SameSite: cookieSameSite(name),
	}
	if maxAge != 0 {
		c.MaxAge = maxAge
	}
	http.SetCookie(w, c)
}

func clearCookie(w http.ResponseWriter, name, path string) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: "", Path: path, MaxAge: -1,
		Secure: true, HttpOnly: true, SameSite: cookieSameSite(name),
	})
}

func seal(kind, id string, key []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(kind))
	mac.Write([]byte{0})
	mac.Write([]byte(id))
	return id + "." + hex.EncodeToString(mac.Sum(nil))
}

func openSeal(kind, token string, key []byte) (string, bool) {
	id, mac, ok := strings.Cut(token, ".")
	if !ok || id == "" || len(id) > 80 {
		return "", false
	}
	got, err := hex.DecodeString(mac)
	if err != nil {
		return "", false
	}
	expect := hmac.New(sha256.New, key)
	expect.Write([]byte(kind))
	expect.Write([]byte{0})
	expect.Write([]byte(id))
	if !hmac.Equal(got, expect.Sum(nil)) {
		return "", false
	}
	return id, true
}

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func (s *Server) clientIP(r *http.Request) string {
	s.mu.Lock()
	trusted := s.trusted
	s.mu.Unlock()
	return clientAddr(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), trusted)
}

func remoteHost(remote string) string {
	host, _, err := net.SplitHostPort(remote)
	if err != nil || host == "" {
		if remote == "" {
			return "unknown"
		}
		return remote
	}
	return host
}

// clientAddr returns the connection address unless that hop is trusted.
// A trusted hop walks X-Forwarded-For from the right and skips other trusted hops.
// An entry that is not an IP, including a blank, "unknown", or host:port, stops
// the walk. The address is then the last trusted hop, not a value further left
// that the client chose.
func clientAddr(remote, forwarded string, trusted []*net.IPNet) string {
	host := remoteHost(remote)
	if len(trusted) == 0 || !trustedIP(host, trusted) {
		return host
	}
	last := host
	parts := strings.Split(forwarded, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		item := strings.TrimSpace(parts[i])
		if net.ParseIP(item) == nil {
			return last
		}
		if trustedIP(item, trusted) {
			last = item
			continue
		}
		return item
	}
	return last
}

func trustedIP(raw string, nets []*net.IPNet) bool {
	ip := net.ParseIP(raw)
	if ip == nil {
		return false
	}
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// ParseTrustedProxies parses a comma-separated list of IPs and CIDRs.
// A prefix broader than /8 for IPv4 or /32 for IPv6 is refused.
func ParseTrustedProxies(raw string) ([]*net.IPNet, error) {
	return parseTrustedProxies(raw, false)
}

// ParseTrustedProxiesAllowWide is ParseTrustedProxies with the broad-prefix
// refusal turned off. Call it only when the operator set the override flag.
func ParseTrustedProxiesAllowWide(raw string) ([]*net.IPNet, error) {
	return parseTrustedProxies(raw, true)
}

func parseTrustedProxies(raw string, allowWide bool) ([]*net.IPNet, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var out []*net.IPNet
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "/") {
			_, n, err := net.ParseCIDR(part)
			if err != nil {
				return nil, err
			}
			var ones, bits int
			n, ones, bits = normalizeProxy(n)
			if ones == 0 {
				return nil, errors.New("trusted proxy must not match every address")
			}
			if !allowWide && bits == 32 && ones < 8 {
				return nil, errors.New("trusted proxy is broader than /8")
			}
			if !allowWide && bits == 128 && ones < 32 {
				return nil, errors.New("trusted proxy is broader than /32")
			}
			out = append(out, n)
			continue
		}
		ip := net.ParseIP(part)
		if ip == nil {
			return nil, errors.New("trusted proxy is not an address")
		}
		out = append(out, oneIP(ip))
	}
	return out, nil
}

// normalizeProxy turns an IPv4-mapped prefix into an IPv4 prefix so
// ::ffff:0.0.0.0/96 is judged as /0, not as an IPv6 /96.
func normalizeProxy(n *net.IPNet) (*net.IPNet, int, int) {
	ones, bits := n.Mask.Size()
	if bits == 128 && n.IP.To4() != nil {
		if ones < 96 {
			ones = 0
		} else {
			ones -= 96
		}
		bits = 32
		ip := n.IP.To4().Mask(net.CIDRMask(ones, 32))
		return &net.IPNet{IP: ip, Mask: net.CIDRMask(ones, 32)}, ones, bits
	}
	return n, ones, bits
}

func oneIP(ip net.IP) *net.IPNet {
	if v4 := ip.To4(); v4 != nil {
		return &net.IPNet{IP: v4, Mask: net.CIDRMask(32, 32)}
	}
	return &net.IPNet{IP: ip, Mask: net.CIDRMask(128, 128)}
}

type renderHostSnapshot struct {
	defaultMeta      host.HostInfo
	dockerMeta       host.HostInfo
	hasMultipleHosts bool
	hasMicroVMHost   bool
	hasDockerHost    bool
}

func (s *Server) renderHostSnapshot() renderHostSnapshot {
	s.mu.Lock()
	machine := s.machine
	micro, hasMicroEntry := s.hosts[store.HostKindMicroVM]
	docker, hasDockerEntry := s.hosts[store.HostKindDocker]
	s.mu.Unlock()

	snap := renderHostSnapshot{
		defaultMeta: hostMetaOf(machine),
	}
	avail := 0
	if hasMicroEntry && micro.host != nil && micro.image != "" && micro.controlURL != "" {
		snap.hasMicroVMHost = true
		avail++
	}
	if hasDockerEntry && docker.host != nil && docker.image != "" && docker.controlURL != "" {
		snap.hasDockerHost = true
		snap.dockerMeta = hostMetaOf(docker.host)
		avail++
	}
	snap.hasMultipleHosts = avail > 1
	return snap
}

func (s *Server) render(w http.ResponseWriter, status int, name string, p page) error {
	snap := s.renderHostSnapshot()
	if p.HostKind == "" {
		p.HostKind = snap.defaultMeta.Kind
	}
	if p.HostCapacity == "" {
		p.HostCapacity = hostCapacityText(snap.defaultMeta)
	}
	p.HasMultipleHosts = snap.hasMultipleHosts
	p.HasMicroVMHost = snap.hasMicroVMHost
	p.HasDockerHost = snap.hasDockerHost
	if p.HasDockerHost && p.DockerCapacity == "" {
		p.DockerCapacity = hostCapacityText(snap.dockerMeta)
	}
	buf := getRenderBuf()
	defer putRenderBuf(buf)
	if err := views.ExecuteTemplate(buf, name, p); err != nil {
		s.logger().Error("render failed",
			"template", name,
			"exception.type", "RenderError",
			"exception.message", fmt.Sprintf("render %s failed", name),
		)
		http.Error(w, "Error", http.StatusInternalServerError)
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, err := w.Write(buf.Bytes())
	return err
}

func writeText(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	writeText(w, http.StatusNotFound, "Not found\n")
}

func mapStoreErr(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeText(w, http.StatusNotFound, "Not found\n")
	case errors.Is(err, store.ErrProtected), errors.Is(err, store.ErrInvalid):
		writeText(w, http.StatusBadRequest, "Bad request\n")
	case errors.Is(err, store.ErrConflict):
		writeText(w, http.StatusConflict, "Conflict\n")
	case errors.Is(err, store.ErrQuota):
		writeText(w, http.StatusConflict, "Agent limit reached\n")
	default:
		p := requestLogPath(r.URL.Path)
		attrs := append(traceAttrs(r.Context()),
			slog.String("path", p),
			slog.String("exception.type", "StoreError"),
			slog.String("exception.message", "store error on "+p),
		)
		slog.Default().LogAttrs(r.Context(), slog.LevelError, "store error", attrs...)
		writeText(w, http.StatusInternalServerError, "Error\n")
	}
	return true
}

func userAgent(r *http.Request) string {
	ua := r.UserAgent()
	if len(ua) > 300 {
		ua = ua[:300]
	}
	return ua
}
