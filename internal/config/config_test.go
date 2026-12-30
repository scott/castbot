package config

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeSessionKey() string {
	return hex.EncodeToString(bytes.Repeat([]byte{0x5a}, 32))
}

func fakeSecretsKey() string {
	return hex.EncodeToString(bytes.Repeat([]byte{0x3c}, 32))
}

func TestRejectsLoosePermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "castbot.env")
	body := "CASTBOT_SESSION_KEY=" + fakeSessionKey() + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFile(path); err == nil {
		t.Fatal("expected mode 0644 to be rejected")
	}
}

func TestLoadFileAccepts0640AndExportsOAuthAndProviderKeys(t *testing.T) {
	t.Setenv("CASTBOT_OAUTH_GITHUB_CLIENT_ID", "")
	os.Unsetenv("CASTBOT_OAUTH_GITHUB_CLIENT_ID")
	t.Setenv("CASTBOT_OAUTH_GITHUB_CLIENT_SECRET", "already-set")
	t.Setenv("CASTBOT_PROVIDER_KEY_OPENAI", "")
	os.Unsetenv("CASTBOT_PROVIDER_KEY_OPENAI")
	t.Setenv("OLLAMA_BASE_URL", "")
	os.Unsetenv("OLLAMA_BASE_URL")
	t.Cleanup(func() {
		os.Unsetenv("CASTBOT_OAUTH_GITHUB_CLIENT_ID")
		os.Unsetenv("CASTBOT_PROVIDER_KEY_OPENAI")
		os.Unsetenv("OLLAMA_BASE_URL")
	})

	dir := t.TempDir()
	path := filepath.Join(dir, "castbot.env")
	body := "" +
		"CASTBOT_SESSION_KEY=" + fakeSessionKey() + "\n" +
		"CASTBOT_SECRETS_KEY=" + fakeSecretsKey() + "\n" +
		"CASTBOT_OAUTH_GITHUB_CLIENT_ID=demo-client-id\n" +
		"CASTBOT_OAUTH_GITHUB_CLIENT_SECRET=from-file\n" +
		"CASTBOT_PROVIDER_KEY_OPENAI=demo-openai-key\n" +
		"OLLAMA_BASE_URL=http://127.0.0.1:11434\n"
	if err := os.WriteFile(path, []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFile(path); err != nil {
		t.Fatalf("LoadFile 0640 failed: %v", err)
	}
	if got := os.Getenv("CASTBOT_OAUTH_GITHUB_CLIENT_ID"); got != "demo-client-id" {
		t.Fatalf("CASTBOT_OAUTH_GITHUB_CLIENT_ID = %q", got)
	}
	if got := os.Getenv("CASTBOT_OAUTH_GITHUB_CLIENT_SECRET"); got != "already-set" {
		t.Fatalf("process env overridden: %q", got)
	}
	if got := os.Getenv("CASTBOT_PROVIDER_KEY_OPENAI"); got != "demo-openai-key" {
		t.Fatalf("CASTBOT_PROVIDER_KEY_OPENAI = %q", got)
	}
	if got := os.Getenv("OLLAMA_BASE_URL"); got != "http://127.0.0.1:11434" {
		t.Fatalf("OLLAMA_BASE_URL = %q", got)
	}
}

func TestLoadKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "castbot.env")
	body := "" +
		"# placeholder comment\n" +
		"CASTBOT_SESSION_KEY=" + fakeSessionKey() + "\n" +
		"CASTBOT_SECRETS_KEY=" + fakeSecretsKey() + "\n" +
		"CASTBOT_ADDR=127.0.0.1:9\n" +
		"CASTBOT_DB=" + filepath.Join(dir, "t.db") + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.SessionKey) != 32 || cfg.Addr != "127.0.0.1:9" {
		t.Fatalf("cfg %+v", cfg.Addr)
	}
	t.Setenv("CASTBOT_ADDR", "127.0.0.1:10")
	cfg, err = LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Addr != "127.0.0.1:10" {
		t.Fatalf("addr override %s", cfg.Addr)
	}
}

func TestUpdateModeIsOptional(t *testing.T) {
	// A CASTBOT_UPDATE_MODE in the shell running the tests must not decide
	// the result. Clear it for this test; t.Setenv restores it afterwards.
	t.Setenv("CASTBOT_UPDATE_MODE", "")
	os.Unsetenv("CASTBOT_UPDATE_MODE")
	dir := t.TempDir()
	path := filepath.Join(dir, "castbot.env")
	body := "CASTBOT_SESSION_KEY=" + fakeSessionKey() + "\nCASTBOT_SECRETS_KEY=" + fakeSecretsKey() + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UpdateMode != "" {
		t.Fatalf("mode %q", cfg.UpdateMode)
	}
	body += "CASTBOT_UPDATE_MODE=off\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UpdateMode != "off" {
		t.Fatalf("file mode %q", cfg.UpdateMode)
	}
	t.Setenv("CASTBOT_UPDATE_MODE", "auto")
	cfg, err = LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UpdateMode != "auto" {
		t.Fatalf("env mode %q", cfg.UpdateMode)
	}
	t.Setenv("CASTBOT_UPDATE_MODE", "sometimes")
	cfg, err = LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UpdateMode != "off" {
		t.Fatalf("invalid env overrode %q", cfg.UpdateMode)
	}
}

func TestIgnoresAmbientDigitalOceanToken(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "castbot.env")
	body := "CASTBOT_SESSION_KEY=" + fakeSessionKey() + "\nCASTBOT_SECRETS_KEY=" + fakeSecretsKey() + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	// A CASTBOT_DO_TOKEN in the shell running the tests must not decide the
	// result. Clear it for this test; t.Setenv restores it afterwards.
	t.Setenv("CASTBOT_DO_TOKEN", "")
	os.Unsetenv("CASTBOT_DO_TOKEN")
	t.Setenv("DIGITALOCEAN_ACCESS_TOKEN", "ambient-access-token")
	t.Setenv("DIGITALOCEAN_TOKEN", "ambient-token")
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Never print a token value here. Only say whether one was adopted.
	if cfg.MachineToken != "" || cfg.Image != "" || cfg.PublicURL != "" {
		t.Fatalf("ambient config was adopted: token set %v, image set %v, public URL set %v", cfg.MachineToken != "", cfg.Image != "", cfg.PublicURL != "")
	}
	t.Setenv("CASTBOT_DO_TOKEN", "castbot-file-token")
	cfg, err = LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MachineToken != "castbot-file-token" {
		t.Fatalf("env token not adopted: token set %v", cfg.MachineToken != "")
	}
	if strings.Contains(cfg.MachineToken, "ambient") {
		t.Fatal("ambient token leaked into the machine token")
	}
}

func TestRejectDevEchoOnPublicHTTPS(t *testing.T) {
	cfg := Config{DevEcho: true, PublicURL: "https://castbot.example"}
	if err := cfg.RejectDevEcho(); err == nil {
		t.Fatal("expected refusal")
	}
	cfg.PublicURL = "https://localhost:8080"
	if err := cfg.RejectDevEcho(); err != nil {
		t.Fatal(err)
	}
	cfg.PublicURL = "https://127.0.0.1"
	if err := cfg.RejectDevEcho(); err != nil {
		t.Fatal(err)
	}
	cfg.PublicURL = "http://castbot.example"
	if err := cfg.RejectDevEcho(); err != nil {
		t.Fatal(err)
	}
	cfg.DevEcho = false
	cfg.PublicURL = "https://castbot.example"
	if err := cfg.RejectDevEcho(); err != nil {
		t.Fatal(err)
	}
}

func TestRejectsZeroKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "castbot.env")
	body := "CASTBOT_SESSION_KEY=" + strings.Repeat("0", 64) + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFile(path); err == nil {
		t.Fatal("expected zero key to be rejected")
	}
}

func TestRejectsBadSecretsKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "castbot.env")
	write := func(extra string) {
		t.Helper()
		body := "CASTBOT_SESSION_KEY=" + fakeSessionKey() + "\n" + extra
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("")
	if _, err := LoadFile(path); err == nil {
		t.Fatal("expected a missing secrets key to be rejected")
	}
	write("CASTBOT_SECRETS_KEY=abcd\n")
	if _, err := LoadFile(path); err == nil {
		t.Fatal("expected a short secrets key to be rejected")
	}
	write("CASTBOT_SECRETS_KEY=" + strings.Repeat("0", 64) + "\n")
	if _, err := LoadFile(path); err == nil {
		t.Fatal("expected an all-zero secrets key to be rejected")
	}
}

func TestRejectsSecretsKeyMatchingSession(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "castbot.env")
	same := fakeSessionKey()
	body := "CASTBOT_SESSION_KEY=" + same + "\nCASTBOT_SECRETS_KEY=" + same + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadFile(path)
	if err == nil {
		t.Fatal("expected equal keys to be rejected")
	}
	if strings.Contains(err.Error(), same) {
		t.Fatal("error included a key")
	}
}

func TestLoadSMTPConfig(t *testing.T) {
	for _, k := range []string{
		"CASTBOT_SMTP_HOST", "CASTBOT_SMTP_PORT", "CASTBOT_SMTP_USER",
		"CASTBOT_SMTP_PASS", "CASTBOT_SMTP_FROM", "CASTBOT_SMTP_TLS",
	} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "castbot.env")
	base := "CASTBOT_SESSION_KEY=" + fakeSessionKey() + "\nCASTBOT_SECRETS_KEY=" + fakeSecretsKey() + "\n"

	// Unset SMTP leaves fields empty/zero.
	if err := os.WriteFile(path, []byte(base), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SMTPHost != "" || cfg.SMTPPort != 0 || cfg.SMTPTLS != "" {
		t.Fatalf("expected empty smtp defaults, got host=%q port=%d tls=%q", cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPTLS)
	}

	// Host set applies default port 587 and tls starttls.
	body := base +
		"CASTBOT_SMTP_HOST=smtp.example.invalid\n" +
		"CASTBOT_SMTP_USER=alerts\n" +
		"CASTBOT_SMTP_PASS=demo-pass-value\n" +
		"CASTBOT_SMTP_FROM=alerts@example.invalid\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SMTPHost != "smtp.example.invalid" || cfg.SMTPPort != 587 || cfg.SMTPTLS != "starttls" ||
		cfg.SMTPUser != "alerts" || cfg.SMTPPass != "demo-pass-value" || cfg.SMTPFrom != "alerts@example.invalid" {
		t.Fatalf("unexpected smtp config: host=%q port=%d tls=%q user=%q from=%q", cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPTLS, cfg.SMTPUser, cfg.SMTPFrom)
	}

	// Env overrides port and TLS mode.
	t.Setenv("CASTBOT_SMTP_PORT", "465")
	t.Setenv("CASTBOT_SMTP_TLS", "IMPLICIT")
	cfg, err = LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SMTPPort != 465 || cfg.SMTPTLS != "implicit" {
		t.Fatalf("env override failed: port=%d tls=%q", cfg.SMTPPort, cfg.SMTPTLS)
	}

	// Invalid port rejected without leaking password.
	t.Setenv("CASTBOT_SMTP_PORT", "70000")
	t.Setenv("CASTBOT_SMTP_TLS", "starttls")
	_, err = LoadFile(path)
	if err == nil {
		t.Fatal("expected invalid smtp port error")
	}
	if strings.Contains(err.Error(), "demo-pass-value") {
		t.Fatal("error leaked smtp password")
	}

	// Invalid TLS mode rejected.
	t.Setenv("CASTBOT_SMTP_PORT", "587")
	t.Setenv("CASTBOT_SMTP_TLS", "sslv3")
	_, err = LoadFile(path)
	if err == nil {
		t.Fatal("expected invalid smtp tls error")
	}
}

func TestLoadHostBackendAndDockerConfig(t *testing.T) {
	for _, k := range []string{
		"CASTBOT_HOST",
		"CASTBOT_DOCKER_SOCKET",
		"CASTBOT_DOCKER_NETWORK",
		"CASTBOT_DOCKER_CONTROL_ADDR",
		"CASTBOT_DOCKER_CONTROL_PORT",
		"CASTBOT_DOCKER_PAUSE_MODE",
		"CASTBOT_DOCKER_HOST_ADDR",
		"DOCKER_HOST",
	} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "castbot.env")
	base := "CASTBOT_SESSION_KEY=" + fakeSessionKey() + "\nCASTBOT_SECRETS_KEY=" + fakeSecretsKey() + "\n"

	// Backwards compatible defaults when CASTBOT_HOST is unset.
	if err := os.WriteFile(path, []byte(base), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile defaults: %v", err)
	}
	if cfg.HostBackend != "" || cfg.EffectiveHostBackend() != "digitalocean" {
		t.Fatalf("HostBackend=%q effective=%q", cfg.HostBackend, cfg.EffectiveHostBackend())
	}
	if cfg.DockerSocket != "/var/run/docker.sock" ||
		cfg.DockerNetwork != "castbot-agents" ||
		cfg.DockerControlAddr != "" ||
		cfg.DockerControlPort != 8443 ||
		cfg.EffectiveDockerControlAddr() != ":8443" ||
		cfg.DockerPauseMode != "stop" ||
		cfg.DockerHostAddr != "host.docker.internal" {
		t.Fatalf("unexpected docker defaults: %+v", cfg)
	}

	// DOCKER_HOST fallback when CASTBOT_DOCKER_SOCKET is unset.
	t.Setenv("DOCKER_HOST", "unix:///run/user/1000/docker.sock")
	cfg, err = LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile DOCKER_HOST fallback: %v", err)
	}
	if cfg.DockerSocket != "unix:///run/user/1000/docker.sock" {
		t.Fatalf("DockerSocket = %q, want DOCKER_HOST fallback", cfg.DockerSocket)
	}

	// File settings for Docker backend and overrides.
	body := base +
		"CASTBOT_HOST=DOCKER\n" +
		"CASTBOT_IMAGE=castbot-runtime:local\n" +
		"CASTBOT_DOCKER_SOCKET=/tmp/custom-docker.sock\n" +
		"CASTBOT_DOCKER_NETWORK=castbot-custom\n" +
		"CASTBOT_DOCKER_CONTROL_ADDR=127.0.0.1:9443\n" +
		"CASTBOT_DOCKER_CONTROL_PORT=9444\n" +
		"CASTBOT_DOCKER_PAUSE_MODE=PAUSE\n" +
		"CASTBOT_DOCKER_HOST_ADDR=172.17.0.1\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile docker config: %v", err)
	}
	if cfg.HostBackend != "docker" || cfg.EffectiveHostBackend() != "docker" {
		t.Fatalf("HostBackend=%q effective=%q", cfg.HostBackend, cfg.EffectiveHostBackend())
	}
	if cfg.MachineToken != "" || cfg.PublicURL != "" {
		t.Fatalf("docker mode should not require DO token or public URL")
	}
	if cfg.DockerSocket != "/tmp/custom-docker.sock" ||
		cfg.DockerNetwork != "castbot-custom" ||
		cfg.DockerControlAddr != "127.0.0.1:9443" ||
		cfg.EffectiveDockerControlAddr() != "127.0.0.1:9443" ||
		cfg.DockerControlPort != 9444 ||
		cfg.DockerPauseMode != "pause" ||
		cfg.DockerHostAddr != "172.17.0.1" {
		t.Fatalf("unexpected docker file overrides: %+v", cfg)
	}

	// Process env overrides file values.
	t.Setenv("CASTBOT_HOST", "both")
	cfg, err = LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile both mode: %v", err)
	}
	if cfg.HostBackend != "both" || cfg.EffectiveHostBackend() != "both" || !cfg.WantsMicroVM() || !cfg.WantsDocker() {
		t.Fatalf("both mode flags failed: host=%q effective=%q micro=%v docker=%v", cfg.HostBackend, cfg.EffectiveHostBackend(), cfg.WantsMicroVM(), cfg.WantsDocker())
	}

	t.Setenv("CASTBOT_HOST", "digitalocean")
	t.Setenv("CASTBOT_DOCKER_NETWORK", "env-net")
	t.Setenv("CASTBOT_DOCKER_CONTROL_PORT", "8445")
	t.Setenv("CASTBOT_DOCKER_PAUSE_MODE", "stop")
	t.Setenv("CASTBOT_DOCKER_HOST_ADDR", "host.local.test")
	cfg, err = LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile env overrides: %v", err)
	}
	if cfg.HostBackend != "digitalocean" || cfg.EffectiveHostBackend() != "digitalocean" || !cfg.WantsMicroVM() || cfg.WantsDocker() {
		t.Fatalf("env CASTBOT_HOST override failed: %q", cfg.HostBackend)
	}
	if cfg.DockerNetwork != "env-net" || cfg.DockerControlPort != 8445 || cfg.DockerPauseMode != "stop" || cfg.DockerHostAddr != "host.local.test" {
		t.Fatalf("env docker overrides failed: %+v", cfg)
	}

	// Invalid CASTBOT_HOST rejected.
	t.Setenv("CASTBOT_HOST", "kubernetes")
	if _, err := LoadFile(path); err == nil {
		t.Fatal("expected invalid CASTBOT_HOST error")
	}
	t.Setenv("CASTBOT_HOST", "docker")

	// Invalid CASTBOT_DOCKER_PAUSE_MODE rejected.
	t.Setenv("CASTBOT_DOCKER_PAUSE_MODE", "hibernate")
	if _, err := LoadFile(path); err == nil {
		t.Fatal("expected invalid CASTBOT_DOCKER_PAUSE_MODE error")
	}
	t.Setenv("CASTBOT_DOCKER_PAUSE_MODE", "stop")

	// Invalid CASTBOT_DOCKER_CONTROL_PORT rejected.
	t.Setenv("CASTBOT_DOCKER_CONTROL_PORT", "70000")
	if _, err := LoadFile(path); err == nil {
		t.Fatal("expected invalid CASTBOT_DOCKER_CONTROL_PORT error")
	}
	t.Setenv("CASTBOT_DOCKER_CONTROL_PORT", "0")
	if _, err := LoadFile(path); err == nil {
		t.Fatal("expected zero CASTBOT_DOCKER_CONTROL_PORT error")
	}
}

func TestLoadLogConfig(t *testing.T) {
	for _, k := range []string{"CASTBOT_LOG_FORMAT", "CASTBOT_LOG_LEVEL"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "castbot.env")
	base := "CASTBOT_SESSION_KEY=" + fakeSessionKey() + "\nCASTBOT_SECRETS_KEY=" + fakeSecretsKey() + "\n"

	if err := os.WriteFile(path, []byte(base), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile defaults: %v", err)
	}
	if cfg.LogFormat != "text" || cfg.LogLevel != "info" {
		t.Fatalf("defaults = (%q, %q), want (text, info)", cfg.LogFormat, cfg.LogLevel)
	}

	body := base + "CASTBOT_LOG_FORMAT=JSON\nCASTBOT_LOG_LEVEL=WARNING\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile json/warn: %v", err)
	}
	if cfg.LogFormat != "json" || cfg.LogLevel != "warn" {
		t.Fatalf("file = (%q, %q), want (json, warn)", cfg.LogFormat, cfg.LogLevel)
	}

	t.Setenv("CASTBOT_LOG_FORMAT", "text")
	t.Setenv("CASTBOT_LOG_LEVEL", "debug")
	cfg, err = LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile env override: %v", err)
	}
	if cfg.LogFormat != "text" || cfg.LogLevel != "debug" {
		t.Fatalf("env override = (%q, %q), want (text, debug)", cfg.LogFormat, cfg.LogLevel)
	}

	t.Setenv("CASTBOT_LOG_FORMAT", "xml")
	if _, err := LoadFile(path); err == nil {
		t.Fatal("expected invalid CASTBOT_LOG_FORMAT error")
	}
	t.Setenv("CASTBOT_LOG_FORMAT", "json")
	t.Setenv("CASTBOT_LOG_LEVEL", "verbose")
	if _, err := LoadFile(path); err == nil {
		t.Fatal("expected invalid CASTBOT_LOG_LEVEL error")
	}
}
