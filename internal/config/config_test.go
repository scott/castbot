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

func TestLoadOAuthFile(t *testing.T) {
	idKey := "CASTBOT_OAUTH_FILETEST_CLIENT_ID"
	secretKey := "CASTBOT_OAUTH_FILETEST_CLIENT_SECRET"
	t.Setenv(idKey, "")
	os.Unsetenv(idKey)
	t.Setenv(secretKey, "")
	os.Unsetenv(secretKey)
	t.Setenv("CASTBOT_OAUTH_ENVONLY_CLIENT_ID", "env-only-id")
	dir := t.TempDir()
	path := filepath.Join(dir, "castbot.env")
	body := "" +
		"CASTBOT_SESSION_KEY=" + fakeSessionKey() + "\n" +
		"CASTBOT_SECRETS_KEY=" + fakeSecretsKey() + "\n" +
		idKey + "=\"cid-file\"\n" +
		secretKey + "='csecret-file'\n" +
		"CASTBOT_OAUTH_OTHER_CLIENT_ID=cid-other\n" +
		"CASTBOT_OAUTH_OTHER_CLIENT_SECRET=\n" +
		"CASTBOT_OAUTH_slack_CLIENT_ID=cid-lower\n" +
		"CASTBOT_OAUTH_FILETEST_TOKEN=not-a-pair\n" +
		"CASTBOT_NOT_OAUTH=nope\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv(idKey) != "" || os.Getenv(secretKey) != "" {
		t.Fatal("file exported")
	}
	if _, ok := cfg.OAuthFile["CASTBOT_OAUTH_ENVONLY_CLIENT_ID"]; ok {
		t.Fatal("process env copied")
	}
	if len(cfg.OAuthFile) != 3 {
		t.Fatalf("pairs %d", len(cfg.OAuthFile))
	}
	if cfg.OAuthFile[idKey] != "cid-file" {
		t.Fatal("file client id")
	}
	if cfg.OAuthFile[secretKey] != "csecret-file" {
		t.Fatal("file client secret")
	}
	if cfg.OAuthFile["CASTBOT_OAUTH_OTHER_CLIENT_ID"] != "cid-other" {
		t.Fatal("other id")
	}
	if _, ok := cfg.OAuthFile["CASTBOT_OAUTH_OTHER_CLIENT_SECRET"]; ok {
		t.Fatal("empty secret kept")
	}
	if _, ok := cfg.OAuthFile["CASTBOT_OAUTH_slack_CLIENT_ID"]; ok {
		t.Fatal("lower id kept")
	}
	if _, ok := cfg.OAuthFile["CASTBOT_OAUTH_FILETEST_TOKEN"]; ok || cfg.OAuthFile["CASTBOT_NOT_OAUTH"] != "" {
		t.Fatal("unrelated key kept")
	}
}
