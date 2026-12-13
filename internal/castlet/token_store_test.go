package castlet

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/scott/castbot/internal/bundle"
	"github.com/scott/castbot/internal/runtime"
)

type fakeControlPlane struct {
	mu             sync.Mutex
	bootstrapTok   string
	bootstrapUsed  bool
	bootstrapCalls int
	issuedToken    string
	validTokens    map[string]bool
	seenBearers    []string
	rejectSecrets  map[string]bool
	bundleRaw      []byte
	bundleSum      string
}

func newFakeControlPlane(t *testing.T, bootstrapTok, issuedToken string) (*fakeControlPlane, *httptest.Server) {
	t.Helper()
	raw, sum, err := bundle.Archive("name: Atlas\n", "Reply briefly.\n")
	if err != nil {
		t.Fatal(err)
	}
	fc := &fakeControlPlane{
		bootstrapTok:  bootstrapTok,
		issuedToken:   issuedToken,
		validTokens:   map[string]bool{},
		rejectSecrets: map[string]bool{},
		bundleRaw:     raw,
		bundleSum:     sum,
	}
	srv := httptest.NewServer(fc)
	t.Cleanup(srv.Close)
	return fc, srv
}

func (f *fakeControlPlane) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.seenBearers = append(f.seenBearers, auth)
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/bootstrap"):
		f.bootstrapCalls++
		if f.bootstrapUsed || auth != f.bootstrapTok || f.bootstrapTok == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		f.bootstrapUsed = true
		f.validTokens[f.issuedToken] = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"token": f.issuedToken})
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/bundle"):
		if !f.validTokens[auth] {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("X-Castbot-Bundle-SHA256", f.bundleSum)
		w.Header().Set("X-Castbot-Bundle-Version", "1")
		_, _ = w.Write(f.bundleRaw)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/secrets"):
		if !f.validTokens[auth] || f.rejectSecrets[auth] {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"secrets":[]}`))
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/cli-tokens"):
		if !f.validTokens[auth] {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tokens":[]}`))
	default:
		http.NotFound(w, r)
	}
}

func TestAgentTokenPersistsAcrossRestart(t *testing.T) {
	echo := runtime.NewEcho(runtime.EchoOptions{Name: "Atlas"})
	t.Cleanup(echo.Close)
	up := httptest.NewServer(echo)
	t.Cleanup(up.Close)

	const bootTok = "cbt_first_boot_secret"
	const agentTok = "cbt_agent_secret_one"
	fc, cp := newFakeControlPlane(t, bootTok, agentTok)

	dir := t.TempDir()
	agentDir := filepath.Join(dir, "agent")

	var logged bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(oldOut) })

	cfg := Config{
		ControlURL: cp.URL,
		AllowHTTP:  true,
		AgentID:    "agt1",
		Bootstrap:  bootTok,
		AgentDir:   agentDir,
		RuntimeURL: up.URL,
	}
	if HasPersistedToken(cfg) {
		t.Fatal("expected no persisted token before first boot")
	}

	first, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(first.Close)
	if err := first.Boot(context.Background()); err != nil {
		t.Fatalf("first boot: %v", err)
	}

	tokenPath := first.tokenFile()
	info, err := os.Lstat(tokenPath)
	if err != nil {
		t.Fatalf("stat persisted token: %v", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode %v, want regular 0600", info.Mode())
	}
	got, err := readTokenFile(tokenPath)
	if err != nil || got != agentTok {
		t.Fatalf("read persisted token: err=%v match=%v", err, got == agentTok)
	}
	if !HasPersistedToken(cfg) {
		t.Fatal("HasPersistedToken should be true after first boot")
	}

	fc.mu.Lock()
	firstBootstrapCalls := fc.bootstrapCalls
	fc.mu.Unlock()
	if firstBootstrapCalls != 1 {
		t.Fatalf("first boot bootstrap calls = %d, want 1", firstBootstrapCalls)
	}

	// Simulate container restart: same consumed bootstrap token (which now returns 401),
	// persisted agent.token still on disk. Boot must skip /bootstrap and succeed.
	restarted, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.Close)
	if err := restarted.Boot(context.Background()); err != nil {
		t.Fatalf("restarted boot: %v", err)
	}
	fc.mu.Lock()
	afterRestartCalls := fc.bootstrapCalls
	fc.mu.Unlock()
	if afterRestartCalls != 1 {
		t.Fatalf("restart called /bootstrap (%d total calls), want 1", afterRestartCalls)
	}

	// Simulate restart with empty bootstrap token and persisted agent.token.
	cfgNoBoot := cfg
	cfgNoBoot.Bootstrap = ""
	if !HasPersistedToken(cfgNoBoot) {
		t.Fatal("HasPersistedToken should be true with empty Bootstrap")
	}
	noBootSup, err := New(cfgNoBoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(noBootSup.Close)
	if err := noBootSup.Boot(context.Background()); err != nil {
		t.Fatalf("no-bootstrap restart boot: %v", err)
	}

	if strings.Contains(logged.String(), bootTok) || strings.Contains(logged.String(), agentTok) {
		t.Fatal("logs leaked token value")
	}
}

func TestPersistedTokenFallsBackToBootstrapOn401(t *testing.T) {
	echo := runtime.NewEcho(runtime.EchoOptions{Name: "Atlas"})
	t.Cleanup(echo.Close)
	up := httptest.NewServer(echo)
	t.Cleanup(up.Close)

	const staleTok = "cbt_revoked_agent_token"
	const freshBoot = "cbt_fresh_bootstrap_token"
	const freshTok = "cbt_fresh_agent_token"
	fc, cp := newFakeControlPlane(t, freshBoot, freshTok)

	dir := t.TempDir()
	agentDir := filepath.Join(dir, "agent")
	tokenPath := filepath.Join(dir, "agent.token")
	if err := writeTokenFile(tokenPath, staleTok); err != nil {
		t.Fatal(err)
	}

	sup, err := New(Config{
		ControlURL: cp.URL,
		AllowHTTP:  true,
		AgentID:    "agt1",
		Bootstrap:  freshBoot,
		AgentDir:   agentDir,
		TokenFile:  tokenPath,
		RuntimeURL: up.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sup.Close)
	if err := sup.Boot(context.Background()); err != nil {
		t.Fatalf("fallback boot: %v", err)
	}

	fc.mu.Lock()
	calls := fc.bootstrapCalls
	fc.mu.Unlock()
	if calls != 1 {
		t.Fatalf("bootstrap calls = %d, want 1", calls)
	}
	got, err := readTokenFile(tokenPath)
	if err != nil || got != freshTok {
		t.Fatalf("updated token mismatch: err=%v match=%v", err, got == freshTok)
	}
}

func TestPersistedTokenFallsBackWhenSecretsRejects401(t *testing.T) {
	echo := runtime.NewEcho(runtime.EchoOptions{Name: "Atlas"})
	t.Cleanup(echo.Close)
	up := httptest.NewServer(echo)
	t.Cleanup(up.Close)

	const staleTok = "cbt_partial_revoked_token"
	const freshBoot = "cbt_fresh_bootstrap_2"
	const freshTok = "cbt_fresh_agent_2"
	fc, cp := newFakeControlPlane(t, freshBoot, freshTok)
	fc.mu.Lock()
	fc.validTokens[staleTok] = true
	fc.rejectSecrets[staleTok] = true
	fc.mu.Unlock()

	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "agent.token")
	if err := writeTokenFile(tokenPath, staleTok); err != nil {
		t.Fatal(err)
	}

	sup, err := New(Config{
		ControlURL: cp.URL,
		AllowHTTP:  true,
		AgentID:    "agt1",
		Bootstrap:  freshBoot,
		AgentDir:   filepath.Join(dir, "agent"),
		TokenFile:  tokenPath,
		RuntimeURL: up.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sup.Close)
	if err := sup.Boot(context.Background()); err != nil {
		t.Fatalf("secrets 401 fallback boot: %v", err)
	}
	got, err := readTokenFile(tokenPath)
	if err != nil || got != freshTok {
		t.Fatalf("updated token mismatch: err=%v match=%v", err, got == freshTok)
	}
}

func TestPersistedTokenRejectsSymlinkAndBroadPermissions(t *testing.T) {
	echo := runtime.NewEcho(runtime.EchoOptions{Name: "Atlas"})
	t.Cleanup(echo.Close)
	up := httptest.NewServer(echo)
	t.Cleanup(up.Close)

	const secretTargetTok = "cbt_symlink_target_token"
	const freshBoot = "cbt_symlink_boot"
	const freshTok = "cbt_symlink_fresh"
	fc, cp := newFakeControlPlane(t, freshBoot, freshTok)
	fc.mu.Lock()
	fc.validTokens[secretTargetTok] = true
	fc.mu.Unlock()

	dir := t.TempDir()
	outside := filepath.Join(dir, "outside-secret")
	if err := os.WriteFile(outside, []byte(secretTargetTok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "agent.token")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Fatal(err)
	}

	// Direct read must reject symlink.
	if _, err := readTokenFile(linkPath); err == nil {
		t.Fatal("readTokenFile followed symlink")
	}

	// Boot with empty bootstrap and symlinked token file must fail and never send target token.
	supFail, err := New(Config{
		ControlURL: cp.URL,
		AllowHTTP:  true,
		AgentID:    "agt1",
		AgentDir:   filepath.Join(dir, "agent"),
		TokenFile:  linkPath,
		RuntimeURL: up.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(supFail.Close)
	if err := supFail.Boot(context.Background()); err == nil {
		t.Fatal("boot succeeded via symlinked token file")
	}
	fc.mu.Lock()
	for _, b := range fc.seenBearers {
		if b == secretTargetTok {
			t.Fatal("symlink target content was sent as bearer token")
		}
	}
	fc.mu.Unlock()

	// Boot with valid bootstrap replaces symlink atomically without modifying outside target.
	supOK, err := New(Config{
		ControlURL: cp.URL,
		AllowHTTP:  true,
		AgentID:    "agt1",
		Bootstrap:  freshBoot,
		AgentDir:   filepath.Join(dir, "agent"),
		TokenFile:  linkPath,
		RuntimeURL: up.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(supOK.Close)
	if err := supOK.Boot(context.Background()); err != nil {
		t.Fatalf("boot replacing symlink: %v", err)
	}
	outsideRaw, err := os.ReadFile(outside)
	if err != nil || strings.TrimSpace(string(outsideRaw)) != secretTargetTok {
		t.Fatal("atomic token write modified symlink target")
	}
	info, err := os.Lstat(linkPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o600 {
		t.Fatalf("replaced token file mode %v err %v", info, err)
	}

	// Broad permissions (0644) must be rejected.
	widePath := filepath.Join(dir, "wide.token")
	if err := os.WriteFile(widePath, []byte("cbt_wide_token\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readTokenFile(widePath); err == nil {
		t.Fatal("readTokenFile accepted 0644 token file")
	}
}

func TestBootContinuesWhenTokenDirMissing(t *testing.T) {
	echo := runtime.NewEcho(runtime.EchoOptions{Name: "Atlas"})
	t.Cleanup(echo.Close)
	up := httptest.NewServer(echo)
	t.Cleanup(up.Close)

	const bootTok = "cbt_no_dir_boot"
	const agentTok = "cbt_no_dir_agent"
	_, cp := newFakeControlPlane(t, bootTok, agentTok)

	var logged bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(oldOut) })

	dir := t.TempDir()
	sup, err := New(Config{
		ControlURL: cp.URL,
		AllowHTTP:  true,
		AgentID:    "agt1",
		Bootstrap:  bootTok,
		AgentDir:   filepath.Join(dir, "agent"),
		TokenFile:  filepath.Join(dir, "does-not-exist", "agent.token"),
		RuntimeURL: up.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sup.Close)
	if err := sup.Boot(context.Background()); err != nil {
		t.Fatalf("boot should succeed when token cannot be persisted: %v", err)
	}
	if strings.Contains(logged.String(), bootTok) || strings.Contains(logged.String(), agentTok) {
		t.Fatal("logs leaked token value")
	}
}
