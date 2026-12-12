package desktop

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
)

func TestServeWithTokenRejectsUnauthenticatedClients(t *testing.T) {
	tok, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	s := NewSession()
	s.UseDriver(&fakeDriver{})
	s.SetMemory(func() int { return 16384 })
	s.SetProfile(t.TempDir())
	s.SetDownloads(t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ServeWithToken(ctx, ln, s, tok) }()
	base := "http://" + ln.Addr().String()

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/health", ""},
		{http.MethodPost, "/call", `{"name":"desktop_open"}`},
		{http.MethodPost, "/held", `{"held":true}`},
		{http.MethodPost, "/launch?name=browser", ""},
		{http.MethodGet, "/live", ""},
	} {
		req, err := http.NewRequest(tc.method, base+tc.path, strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s without token: got %d want 401", tc.method, tc.path, res.StatusCode)
		}
	}

	// Authenticated /health returns a valid server HMAC proof.
	req, err := http.NewRequest(http.MethodGet, base+"/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := ApplyClientAuth(req.Header, tok, http.MethodGet, "/health")
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("authenticated /health got %d", res.StatusCode)
	}
	if !VerifyServerAuth(res.Header, tok, http.MethodGet, "/health", nonce) {
		t.Fatal("server auth header failed verification")
	}

	// Authenticated /call succeeds.
	callReq, err := http.NewRequest(http.MethodPost, base+"/call", bytes.NewReader([]byte(`{"name":"desktop_open","arguments":{}}`)))
	if err != nil {
		t.Fatal(err)
	}
	callNonce, err := ApplyClientAuth(callReq.Header, tok, http.MethodPost, "/call")
	if err != nil {
		t.Fatal(err)
	}
	callRes, err := http.DefaultClient.Do(callReq)
	if err != nil {
		t.Fatal(err)
	}
	callRes.Body.Close()
	if callRes.StatusCode != http.StatusOK || !VerifyServerAuth(callRes.Header, tok, http.MethodPost, "/call", callNonce) {
		t.Fatalf("authenticated /call failed: %d", callRes.StatusCode)
	}

	// Launch token works on /launch?name=browser only, not /held.
	s.mu.Lock()
	launchTok := s.launchToken
	s.mu.Unlock()
	if launchTok == "" {
		t.Fatal("expected launch token to be set")
	}
	lReq, _ := http.NewRequest(http.MethodPost, base+"/launch?name=browser", nil)
	lReq.Header.Set(HeaderLaunchToken, launchTok)
	lRes, err := http.DefaultClient.Do(lReq)
	if err != nil {
		t.Fatal(err)
	}
	lRes.Body.Close()
	if lRes.StatusCode != http.StatusOK {
		t.Fatalf("launch token failed on /launch: %d", lRes.StatusCode)
	}
	badHeld, _ := http.NewRequest(http.MethodPost, base+"/held", strings.NewReader(`{"held":true}`))
	badHeld.Header.Set(HeaderLaunchToken, launchTok)
	badRes, err := http.DefaultClient.Do(badHeld)
	if err != nil {
		t.Fatal(err)
	}
	badRes.Body.Close()
	if badRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("launch token must not authorize /held: %d", badRes.StatusCode)
	}
}
