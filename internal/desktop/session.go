package desktop

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/scott/castbot/internal/connect"
)

const typeCap = 4000

var refPattern = regexp.MustCompile(`^e[1-9][0-9]{0,2}$`)

// OpenOpt is the browser profile and the download directory.
// The profile lives under /app/.local so a replace keeps cookies.
// Downloads land in the workspace the Files panel already lists.
type OpenOpt struct {
	Profile     string
	Downloads   string
	LaunchToken string
	Mode        string
}

// Driver is one browser. The chrome driver is used when none is set.
// A driver must not log page text, frames, or keystrokes.
type Driver interface {
	Open(ctx context.Context, opt OpenOpt) error
	Goto(ctx context.Context, rawURL string) error
	Snapshot(ctx context.Context) (string, error)
	Click(ctx context.Context, ref string) error
	Type(ctx context.Context, ref, text string) error
	Key(ctx context.Context, key string) error
	Scroll(ctx context.Context, dy int) error
	Frame(ctx context.Context) ([]byte, error)
	Pointer(ctx context.Context, kind string, x, y int) error
	Press(ctx context.Context, key string, down bool) error
	Close()
}

// Session is the computer for one agent. Tool calls and the owner's
// pointer share one lock, so a tool cannot click while the person holds it.
type Session struct {
	mu           sync.Mutex
	driver       Driver
	mem          func() int
	profile      string
	downloads    string
	launchToken  string
	mode         string
	opened       bool
	held         bool
	allowPrivate bool
	why          string
}

// NewSession reads the machine size from MemTotal and starts no browser.
func NewSession() *Session {
	return &Session{mem: MemoryMiB}
}

// UseDriver installs a browser. Tests use it so a call does not launch Chromium.
func (s *Session) UseDriver(d Driver) {
	s.mu.Lock()
	s.driver = d
	s.mu.Unlock()
}

// SetMemory replaces the size check. Tests pass 4096 to prove the refusal.
func (s *Session) SetMemory(fn func() int) {
	s.mu.Lock()
	if fn == nil {
		fn = func() int { return 0 }
	}
	s.mem = fn
	s.mu.Unlock()
}

// SetProfile and SetDownloads override the on-disk paths before open.
func (s *Session) SetProfile(dir string) {
	s.mu.Lock()
	s.profile = dir
	s.mu.Unlock()
}

func (s *Session) SetDownloads(dir string) {
	s.mu.Lock()
	s.downloads = dir
	s.mu.Unlock()
}

// SetLaunchToken configures the dedicated token for the Browser launcher icon.
func (s *Session) SetLaunchToken(token string) {
	s.mu.Lock()
	s.launchToken = token
	s.mu.Unlock()
}

// Held reports whether the person has the pointer.
func (s *Session) Held() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held
}

// SetHeld is the owner's take and give-back. It does not log the change.
func (s *Session) SetHeld(v bool) {
	s.mu.Lock()
	s.held = v
	s.mu.Unlock()
}

// Mode reports the active session mode (ModeBrowser or ModeDesktop), or empty when closed.
func (s *Session) Mode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mode
}

// Opened reports whether desktop_open has started the browser.
func (s *Session) Opened() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opened
}

// Call runs one tool. The bool is the MCP isError flag.
func (s *Session) Call(ctx context.Context, name string, args map[string]any) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch name {
	case ToolOpen:
		return s.open(ctx)
	case ToolHandback:
		if !s.opened {
			return NotOpen, true
		}
		s.held = true
		return HandbackWait, false
	}
	if !s.opened {
		return NotOpen, true
	}
	if s.held && blocksWhileHeld(name) {
		return PersonHas, true
	}
	switch name {
	case ToolGoto:
		raw, _ := args["url"].(string)
		clean, ok := cleanURLWithPolicy(raw, s.allowPrivate)
		if !ok {
			return BadURL, true
		}
		if err := s.driver.Goto(ctx, clean); err != nil {
			return speak(err)
		}
		return "Opened " + clean, false
	case ToolSnapshot:
		text, err := s.driver.Snapshot(ctx)
		if err != nil {
			return speak(err)
		}
		text = strings.TrimSpace(text)
		if text == "" {
			return "The page has no controls.", false
		}
		if utf8.RuneCountInString(text) > 6000 {
			text = string([]rune(text)[:6000])
		}
		return text, false
	case ToolClick:
		ref, _ := args["ref"].(string)
		if !refPattern.MatchString(ref) {
			return NotOnPage, true
		}
		if err := s.driver.Click(ctx, ref); err != nil {
			return speak(err)
		}
		return "Clicked " + ref + ".", false
	case ToolType:
		ref, _ := args["ref"].(string)
		text, _ := args["text"].(string)
		if !refPattern.MatchString(ref) {
			return NotOnPage, true
		}
		if text == "" {
			return TextEmpty, true
		}
		if utf8.RuneCountInString(text) > typeCap {
			return TextTooLong, true
		}
		if err := s.driver.Type(ctx, ref, text); err != nil {
			return speak(err)
		}
		return "Typed into " + ref + ".", false
	case ToolKey:
		key, _ := args["key"].(string)
		if !allowedKey(key) {
			return KeyRefused, true
		}
		if err := s.driver.Key(ctx, key); err != nil {
			return speak(err)
		}
		return "Pressed " + key + ".", false
	case ToolScroll:
		dy := intArg(args["dy"])
		if dy > 2000 {
			dy = 2000
		}
		if dy < -2000 {
			dy = -2000
		}
		if err := s.driver.Scroll(ctx, dy); err != nil {
			return speak(err)
		}
		return "Scrolled.", false
	default:
		return "That computer tool is not available.", true
	}
}

// Frame is one JPEG of the screen. It is empty when the computer is closed.
func (s *Session) Frame(ctx context.Context) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.opened || s.driver == nil {
		return nil, false
	}
	buf, err := s.driver.Frame(ctx)
	if err != nil || len(buf) == 0 {
		return nil, false
	}
	return buf, true
}

// Pointer moves or clicks for the person who holds the computer.
// Events are dropped when the agent has the pointer.
func (s *Session) Pointer(ctx context.Context, kind string, x, y int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.opened || !s.held || s.driver == nil {
		return
	}
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	if x >= Width {
		x = Width - 1
	}
	if y >= Height {
		y = Height - 1
	}
	switch kind {
	case "move", "down", "up":
		_ = s.driver.Pointer(ctx, kind, x, y)
	}
}

// Press is a key from the person who holds the computer.
func (s *Session) Press(ctx context.Context, key string, down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.opened || !s.held || s.driver == nil {
		return
	}
	if _, _, ok := ownerChord(key); !ok {
		return
	}
	_ = s.driver.Press(ctx, key, down)
}

// Status is the small note the owner's view reads. It has no page address.
func (s *Session) Status() (open, held bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opened, s.held
}

// ShowBrowser opens the browser window from the desktop Browser icon.
func (s *Session) ShowBrowser() {
	s.mu.Lock()
	d := s.driver
	opened := s.opened
	s.mu.Unlock()
	if !opened || d == nil {
		return
	}
	if sh, ok := d.(interface{ ShowBrowser() }); ok {
		sh.ShowBrowser()
	}
}

// Close stops the browser. It is safe to call more than once.
func (s *Session) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeDriverLocked()
}

// closeDriverLocked drops a running session. The mutex is already held.
func (s *Session) closeDriverLocked() {
	if s.driver != nil {
		s.driver.Close()
		s.driver = nil
	}
	s.opened = false
	s.held = false
	s.mode = ""
}

// Why is the sentence shown while the screen has no picture yet.
func (s *Session) Why() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.opened {
		return ""
	}
	return s.why
}

// OpeningNote returns the initial waiting message appropriate for this machine's tier.
func (s *Session) OpeningNote() string {
	s.mu.Lock()
	memFn := s.mem
	s.mu.Unlock()
	if memFn != nil && ModeForMemory(memFn()) == ModeBrowser {
		return OpeningBrowser
	}
	return Opening
}

func (s *Session) open(ctx context.Context) (string, bool) {
	if s.opened {
		if s.held {
			return PersonHas, true
		}
		if s.captureOK(ctx) {
			return Opened, false
		}
		s.closeDriverLocked()
	}
	memMiB := 0
	if s.mem != nil {
		memMiB = s.mem()
	}
	mode := ModeForMemory(memMiB)
	if mode == "" {
		s.why = TooSmall
		return TooSmall, true
	}
	opt := OpenOpt{Profile: s.profileDir(), Downloads: s.downloadDir(), LaunchToken: s.launchToken, Mode: mode}
	if err := os.MkdirAll(opt.Profile, 0o700); err != nil {
		s.why = CouldNot
		return CouldNot, true
	}
	if err := os.MkdirAll(opt.Downloads, 0o770); err != nil {
		s.why = CouldNot
		return CouldNot, true
	}
	if s.driver == nil {
		d, err := launchDriver(ctx, opt)
		if err != nil {
			text, isErr := speak(err)
			s.why = text
			return text, isErr
		}
		s.driver = d
		s.opened = true
		s.mode = mode
		s.why = ""
		return Opened, false
	}
	if err := s.driver.Open(ctx, opt); err != nil {
		text, isErr := speak(err)
		s.why = text
		return text, isErr
	}
	s.opened = true
	s.mode = mode
	s.why = ""
	return Opened, false
}

// captureOK is one successful screen frame. It is called while s.mu is held.
func (s *Session) captureOK(ctx context.Context) bool {
	if s.driver == nil {
		return false
	}
	d := s.driver
	s.mu.Unlock()
	buf, err := d.Frame(ctx)
	s.mu.Lock()
	return err == nil && len(buf) > 0
}

func (s *Session) profileDir() string {
	if s.profile != "" {
		return s.profile
	}
	if p := strings.TrimSpace(os.Getenv("CASTBOT_DESKTOP_PROFILE")); p != "" {
		return p
	}
	if info, err := os.Stat("/app/.desktop"); err == nil && info.IsDir() {
		return "/app/.desktop/profile"
	}
	return "/app/.local/share/castbot-desktop"
}

func (s *Session) downloadDir() string {
	if s.downloads != "" {
		return s.downloads
	}
	if p := strings.TrimSpace(os.Getenv("CASTBOT_DOWNLOAD_DIR")); p != "" {
		return p
	}
	base := strings.TrimSpace(os.Getenv("CAST_AGENT_DIR"))
	if base == "" {
		base = "/app/agent"
	}
	return filepath.Join(base, "workspace", "downloads")
}

func blocksWhileHeld(name string) bool {
	switch name {
	case ToolGoto, ToolSnapshot, ToolClick, ToolType, ToolKey, ToolScroll:
		return true
	default:
		return false
	}
}

var blockedGotoHosts = map[string]bool{
	"localhost":                  true,
	"localhost.localdomain":      true,
	"ip6-localhost":              true,
	"ip6-loopback":               true,
	"metadata.google.internal":   true,
	"metadata.goog":              true,
	"host.docker.internal":       true,
	"gateway.docker.internal":    true,
	"kubernetes.default.svc":     true,
	"instance-data":              true,
	"instance-data.ec2.internal": true,
}

var blockedGotoSuffixes = []string{
	".localhost",
	".local",
	".internal",
	".localdomain",
	".home.arpa",
}

func cleanURL(raw string) (string, bool) {
	return cleanURLWithPolicy(raw, false)
}

func cleanURLWithPolicy(raw string, allowPrivate bool) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2000 || strings.ContainsAny(raw, "\x00\r\n") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Hostname() == "" {
		return "", false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", false
	}
	if !allowPrivate && !isPublicGotoHost(u.Hostname()) {
		return "", false
	}
	return u.String(), true
}

func isPublicGotoHost(rawHost string) bool {
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(rawHost)), ".")
	if host == "" {
		return false
	}
	if blockedGotoHosts[host] {
		return false
	}
	for _, suf := range blockedGotoSuffixes {
		if strings.HasSuffix(host, suf) {
			return false
		}
	}
	bare := host
	if idx := strings.IndexByte(bare, '%'); idx >= 0 {
		bare = bare[:idx]
	}
	if addr, err := netip.ParseAddr(bare); err == nil {
		addr = addr.Unmap()
		return connect.PublicIP(addr.AsSlice())
	}
	if looksNumericHost(host) {
		return false
	}
	return true
}

func looksNumericHost(host string) bool {
	if host == "" {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" {
			return false
		}
		if strings.HasPrefix(label, "0x") && len(label) > 2 {
			for i := 2; i < len(label); i++ {
				c := label[i]
				if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
					return false
				}
			}
			continue
		}
		for i := 0; i < len(label); i++ {
			if label[i] < '0' || label[i] > '9' {
				return false
			}
		}
	}
	return true
}

func allowedKey(key string) bool {
	switch key {
	case "Enter", "Tab", "Escape", "Backspace", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Home", "End", "PageUp", "PageDown", "Delete":
		return true
	default:
		return false
	}
}

// ownerChord is a key the person can type while they hold the computer.
// The name is the unshifted key. shift is true when the character needs Shift.
func ownerChord(key string) (name string, shift bool, ok bool) {
	if key == "Shift" {
		return "Shift", false, true
	}
	if allowedKey(key) {
		return key, false, true
	}
	if len(key) != 1 {
		return "", false, false
	}
	r := rune(key[0])
	if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
		return key, false, true
	}
	if r >= 'A' && r <= 'Z' {
		return string(r - 'A' + 'a'), true, true
	}
	if row, found := ownerPunct[key]; found {
		return row.name, row.shift, true
	}
	return "", false, false
}

var ownerPunct = map[string]struct {
	name  string
	shift bool
}{
	" ":  {"space", false},
	"-":  {"minus", false},
	"=":  {"equal", false},
	".":  {"period", false},
	",":  {"comma", false},
	"/":  {"slash", false},
	";":  {"semicolon", false},
	"'":  {"apostrophe", false},
	"\\": {"backslash", false},
	"`":  {"grave", false},
	"[":  {"bracketleft", false},
	"]":  {"bracketright", false},
	"!":  {"1", true},
	"@":  {"2", true},
	"#":  {"3", true},
	"$":  {"4", true},
	"%":  {"5", true},
	"^":  {"6", true},
	"&":  {"7", true},
	"*":  {"8", true},
	"(":  {"9", true},
	")":  {"0", true},
	"_":  {"minus", true},
	"+":  {"equal", true},
	":":  {"semicolon", true},
	"\"": {"apostrophe", true},
	"?":  {"slash", true},
	"<":  {"comma", true},
	">":  {"period", true},
	"{":  {"bracketleft", true},
	"}":  {"bracketright", true},
	"|":  {"backslash", true},
	"~":  {"grave", true},
}

func intArg(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	default:
		return 0
	}
}

func speak(err error) (string, bool) {
	if err == nil {
		return "", false
	}
	if errors.Is(err, errNotInstalled) {
		return NotInstalled, true
	}
	if errors.Is(err, errMissingRef) {
		return NotOnPage, true
	}
	return CouldNot, true
}
