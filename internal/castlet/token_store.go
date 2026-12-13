package castlet

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/scott/castbot/internal/tooliso"
)

const (
	agentTokenFile = "agent.token"
	maxTokenBytes  = 4096
)

var errAuthRejected = errors.New("unauthorized")

// HasPersistedToken reports whether a valid persisted agent token file exists
// for cfg without exposing the token value.
func HasPersistedToken(cfg Config) bool {
	path := tokenFilePath(cfg)
	if path == "" {
		return false
	}
	tok, err := readTokenFile(path)
	return err == nil && tok != ""
}

func tokenFilePath(cfg Config) string {
	if strings.TrimSpace(cfg.TokenFile) != "" {
		return strings.TrimSpace(cfg.TokenFile)
	}
	agentDir := cfg.AgentDir
	if agentDir == "" {
		agentDir = "/app/agent"
	}
	return filepath.Join(tooliso.StateDir(agentDir), agentTokenFile)
}

func (s *Supervisor) tokenFile() string {
	return tokenFilePath(s.cfg)
}

func (s *Supervisor) loadPersistedToken() (string, error) {
	path := s.tokenFile()
	if path == "" {
		return "", os.ErrNotExist
	}
	if strings.TrimSpace(s.cfg.TokenFile) == "" {
		stateDir := filepath.Dir(path)
		castletDir := filepath.Dir(stateDir)
		if info, err := os.Lstat(castletDir); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return "", errors.New("persisted token parent is unsafe")
			}
		}
	}
	return readTokenFile(path)
}

func (s *Supervisor) savePersistedToken(token string) error {
	path := s.tokenFile()
	if path == "" {
		return nil
	}
	if strings.TrimSpace(s.cfg.TokenFile) == "" {
		tooliso.PrepareLayout(s.cfg.AgentDir)
		stateDir := filepath.Dir(path)
		castletDir := filepath.Dir(stateDir)
		info, err := os.Lstat(castletDir)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("persisted token parent is unavailable")
		}
	}
	return writeTokenFile(path, token)
}

func readTokenFile(path string) (string, error) {
	dir := filepath.Dir(path)
	df, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	_ = df.Close()

	linfo, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return "", errors.New("persisted token is not a regular file")
	}

	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("persisted token is not a regular file")
	}
	if st.Mode().Perm()&0o077 != 0 {
		return "", errors.New("persisted token permissions are too broad")
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxTokenBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > maxTokenBytes {
		return "", errors.New("persisted token is too large")
	}
	token := strings.TrimSpace(string(raw))
	if token == "" || strings.ContainsAny(token, "\r\n\x00") {
		return "", errors.New("persisted token is empty")
	}
	return token, nil
}

func writeTokenFile(path, token string) error {
	token = strings.TrimSpace(token)
	if token == "" || strings.ContainsAny(token, "\r\n\x00") {
		return errors.New("invalid token")
	}
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	if base == "" || base == "." || base == ".." || strings.Contains(base, "/") {
		return errors.New("invalid token path")
	}
	df, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	_ = df.Close()

	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmpPath := filepath.Join(dir, "."+base+"."+hex.EncodeToString(suffix[:])+".tmp")
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.WriteString(token + "\n"); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
