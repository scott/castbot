// Package config loads the castbot env file.
package config

import (
	"bufio"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/scott/castbot/internal/update"
)

const (
	defaultAddr = "127.0.0.1:8080"
	defaultDB   = "data/castbot.db"
	defaultFile = "castbot.env"
)

// Config is the process configuration. The session key is read only from the env file.
type Config struct {
	EnvFile          string
	Addr             string
	DBPath           string
	RuntimeURL       string
	SessionKey       []byte
	SecretsKey       []byte
	MachineToken     string
	Image            string
	PublicURL        string
	Trusted          string
	AllowWideProxies bool
	// DevEcho turns on the local echo runtime. It is off unless
	// CASTBOT_DEV_ECHO=1. A public https URL refuses it.
	DevEcho bool
	// UpdateMode is off, prompt, or auto when CASTBOT_UPDATE_MODE is set
	// to one of those. An absent or invalid value leaves the field empty
	// so the stored owner choice, or prompt, still applies. The key is
	// optional. A file without it still loads.
	UpdateMode string

	// Instance-level SMTP settings for alert emails.
	SMTPHost string
	SMTPPort int
	SMTPUser string
	SMTPPass string
	SMTPFrom string
	SMTPTLS  string
}

// Load reads CASTBOT_ENV_FILE (or castbot.env). The file must be mode 0600.
// CASTBOT_ADDR and CASTBOT_DB in the process environment override the file.
// The session key is never taken from the process environment.
func Load() (Config, error) {
	path := os.Getenv("CASTBOT_ENV_FILE")
	if path == "" {
		path = defaultFile
	}
	return LoadFile(path)
}

// LoadFile reads one env file.
func LoadFile(path string) (Config, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return Config{}, fmt.Errorf("env file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return Config{}, errors.New("env file must be a regular file")
	}
	if perm := fi.Mode().Perm(); perm != 0o600 && perm != 0o640 {
		return Config{}, fmt.Errorf("env file %s is mode %o, want 0600 or 0640", path, perm)
	}
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()

	vals := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return Config{}, errors.New("env file has a line without an equals sign")
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		val = strings.Trim(val, `"'`)
		vals[key] = val
	}
	if err := sc.Err(); err != nil {
		return Config{}, err
	}
	raw := vals["CASTBOT_SESSION_KEY"]
	key, err := hex.DecodeString(raw)
	if err != nil || len(key) != 32 {
		return Config{}, errors.New("CASTBOT_SESSION_KEY must be 64 hex characters")
	}
	if allZero(key) {
		return Config{}, errors.New("CASTBOT_SESSION_KEY must not be all zeros")
	}
	secrets, err := hex.DecodeString(vals["CASTBOT_SECRETS_KEY"])
	if err != nil || len(secrets) != 32 {
		return Config{}, errors.New("CASTBOT_SECRETS_KEY must be 64 hex characters")
	}
	if allZero(secrets) {
		return Config{}, errors.New("CASTBOT_SECRETS_KEY must not be all zeros")
	}
	if subtle.ConstantTimeCompare(key, secrets) == 1 {
		return Config{}, errors.New("CASTBOT_SECRETS_KEY must not match CASTBOT_SESSION_KEY")
	}
	cfg := Config{
		EnvFile:          path,
		Addr:             vals["CASTBOT_ADDR"],
		DBPath:           vals["CASTBOT_DB"],
		RuntimeURL:       vals["CASTBOT_RUNTIME_URL"],
		SessionKey:       key,
		SecretsKey:       secrets,
		MachineToken:     vals["CASTBOT_DO_TOKEN"],
		Image:            vals["CASTBOT_IMAGE"],
		PublicURL:        vals["CASTBOT_PUBLIC_URL"],
		Trusted:          vals["CASTBOT_TRUSTED_PROXIES"],
		AllowWideProxies: vals["CASTBOT_ALLOW_WIDE_PROXIES"] == "1",
		DevEcho:          vals["CASTBOT_DEV_ECHO"] == "1",
	}
	if mode, ok := update.ParseMode(vals["CASTBOT_UPDATE_MODE"]); ok {
		cfg.UpdateMode = mode
	}
	if cfg.Addr == "" {
		cfg.Addr = defaultAddr
	}
	if cfg.DBPath == "" {
		cfg.DBPath = defaultDB
	}
	if v := os.Getenv("CASTBOT_ADDR"); v != "" {
		cfg.Addr = v
	}
	if v := os.Getenv("CASTBOT_DB"); v != "" {
		cfg.DBPath = v
	}
	if v := os.Getenv("CASTBOT_RUNTIME_URL"); v != "" {
		cfg.RuntimeURL = v
	}
	// Only CASTBOT_DO_TOKEN starts the machine host. A general token in the
	// environment is for other tools and must not be adopted here.
	if v := os.Getenv("CASTBOT_DO_TOKEN"); v != "" {
		cfg.MachineToken = v
	}
	if v := os.Getenv("CASTBOT_IMAGE"); v != "" {
		cfg.Image = v
	}
	if v := os.Getenv("CASTBOT_PUBLIC_URL"); v != "" {
		cfg.PublicURL = v
	}
	if v := os.Getenv("CASTBOT_TRUSTED_PROXIES"); v != "" {
		cfg.Trusted = v
	}
	if v, ok := os.LookupEnv("CASTBOT_ALLOW_WIDE_PROXIES"); ok {
		cfg.AllowWideProxies = v == "1"
	}
	if v, ok := os.LookupEnv("CASTBOT_DEV_ECHO"); ok {
		cfg.DevEcho = v == "1"
	}
	if v, ok := os.LookupEnv("CASTBOT_UPDATE_MODE"); ok {
		if mode, good := update.ParseMode(v); good {
			cfg.UpdateMode = mode
		}
	}
	cfg.SMTPHost = strings.TrimSpace(vals["CASTBOT_SMTP_HOST"])
	if v := strings.TrimSpace(os.Getenv("CASTBOT_SMTP_HOST")); v != "" {
		cfg.SMTPHost = v
	}
	cfg.SMTPUser = strings.TrimSpace(vals["CASTBOT_SMTP_USER"])
	if v := strings.TrimSpace(os.Getenv("CASTBOT_SMTP_USER")); v != "" {
		cfg.SMTPUser = v
	}
	cfg.SMTPPass = vals["CASTBOT_SMTP_PASS"]
	if v, ok := os.LookupEnv("CASTBOT_SMTP_PASS"); ok && v != "" {
		cfg.SMTPPass = v
	}
	cfg.SMTPFrom = strings.TrimSpace(vals["CASTBOT_SMTP_FROM"])
	if v := strings.TrimSpace(os.Getenv("CASTBOT_SMTP_FROM")); v != "" {
		cfg.SMTPFrom = v
	}
	smtpPortRaw := strings.TrimSpace(vals["CASTBOT_SMTP_PORT"])
	if v := strings.TrimSpace(os.Getenv("CASTBOT_SMTP_PORT")); v != "" {
		smtpPortRaw = v
	}
	smtpTLSRaw := strings.TrimSpace(vals["CASTBOT_SMTP_TLS"])
	if v := strings.TrimSpace(os.Getenv("CASTBOT_SMTP_TLS")); v != "" {
		smtpTLSRaw = v
	}
	if smtpPortRaw != "" {
		port, perr := strconv.Atoi(smtpPortRaw)
		if perr != nil || port < 1 || port > 65535 {
			return Config{}, errors.New("CASTBOT_SMTP_PORT must be a number between 1 and 65535")
		}
		cfg.SMTPPort = port
	} else if cfg.SMTPHost != "" {
		cfg.SMTPPort = 587
	}
	if smtpTLSRaw != "" {
		mode := strings.ToLower(smtpTLSRaw)
		switch mode {
		case "starttls", "implicit", "none":
			cfg.SMTPTLS = mode
		default:
			return Config{}, errors.New("CASTBOT_SMTP_TLS must be starttls, implicit, or none")
		}
	} else if cfg.SMTPHost != "" {
		cfg.SMTPTLS = "starttls"
	}
	// Propagate documented env-file keys that downstream packages read via
	// os.Getenv (such as CASTBOT_OAUTH_* and CASTBOT_PROVIDER_KEY_*), keeping
	// any explicitly set process environment value as higher priority.
	for k, v := range vals {
		if v == "" || !isPassthroughEnvKey(k) {
			continue
		}
		if _, exists := os.LookupEnv(k); !exists {
			_ = os.Setenv(k, v)
		}
	}
	return cfg, nil
}

func isPassthroughEnvKey(k string) bool {
	if strings.HasPrefix(k, "CASTBOT_OAUTH_") || strings.HasPrefix(k, "CASTBOT_PROVIDER_KEY_") {
		return true
	}
	return k == "OLLAMA_BASE_URL"
}

// RejectDevEcho reports when the echo flag is set on a public https URL.
// Localhost and a URL that is not https are allowed, so a laptop can still
// use the flag. The check does not print the URL.
func (c Config) RejectDevEcho() error {
	if !c.DevEcho {
		return nil
	}
	u, err := url.Parse(strings.TrimSpace(c.PublicURL))
	if err != nil || u.Host == "" || !strings.EqualFold(u.Scheme, "https") {
		return nil
	}
	host := strings.Trim(strings.ToLower(u.Hostname()), "[]")
	switch host {
	case "localhost", "127.0.0.1", "::1":
		return nil
	default:
		return errors.New("CASTBOT_DEV_ECHO is refused when CASTBOT_PUBLIC_URL is a public https URL")
	}
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}
