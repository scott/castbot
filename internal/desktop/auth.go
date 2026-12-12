package desktop

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"
)

const (
	// HeaderNonce carries a per-request random nonce for mutual desktop auth.
	HeaderNonce = "X-Castbot-Desktop-Nonce"
	// HeaderClientAuth proves the caller holds the per-boot desktop token.
	HeaderClientAuth = "X-Castbot-Desktop-Auth"
	// HeaderServerAuth proves the desktop daemon holds the per-boot desktop token.
	HeaderServerAuth = "X-Castbot-Desktop-Server-Auth"
	// HeaderLaunchToken authenticates the local Browser launcher button only.
	HeaderLaunchToken = "X-Castbot-Desktop-Launch"
)

// NewToken returns a 32-byte random hex token.
func NewToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// SignAuth computes an HMAC-SHA256 tag over role, method, path, and nonce.
func SignAuth(token, role, method, path, nonce string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(role))
	mac.Write([]byte{0})
	mac.Write([]byte(method))
	mac.Write([]byte{0})
	mac.Write([]byte(path))
	mac.Write([]byte{0})
	mac.Write([]byte(nonce))
	return hex.EncodeToString(mac.Sum(nil))
}

// ApplyClientAuth attaches mutual-auth headers to h and returns the nonce used.
func ApplyClientAuth(h http.Header, token, method, path string) (string, error) {
	if token == "" {
		return "", nil
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	nonce := hex.EncodeToString(raw[:])
	h.Set(HeaderNonce, nonce)
	h.Set(HeaderClientAuth, SignAuth(token, "client", method, path, nonce))
	return nonce, nil
}

// VerifyClientAuth checks that r carries a valid client HMAC for token.
func VerifyClientAuth(r *http.Request, token string) (string, bool) {
	if token == "" {
		return "", true
	}
	nonce := strings.TrimSpace(r.Header.Get(HeaderNonce))
	got := strings.TrimSpace(r.Header.Get(HeaderClientAuth))
	if len(nonce) < 16 || len(nonce) > 128 || got == "" {
		return "", false
	}
	want := SignAuth(token, "client", r.Method, r.URL.Path, nonce)
	if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return "", false
	}
	return nonce, true
}

// VerifyServerAuth checks that h carries a valid server HMAC for token and nonce.
func VerifyServerAuth(h http.Header, token, method, path, nonce string) bool {
	if token == "" {
		return true
	}
	got := strings.TrimSpace(h.Get(HeaderServerAuth))
	if got == "" || nonce == "" {
		return false
	}
	want := SignAuth(token, "server", method, path, nonce)
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}
