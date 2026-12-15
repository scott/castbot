package connect

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func customTLSServer(t *testing.T, host string, h http.HandlerFunc) (*httptest.Server, *Dial) {
	t.Helper()
	cert, pool := testCert(t, host)
	ts := httptest.NewUnstartedServer(h)
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	ts.StartTLS()
	dial := &Dial{
		Roots: pool,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", ts.Listener.Addr().String())
		},
	}
	return ts, dial
}

func TestCustomSlugVaultAndHeaderValidation(t *testing.T) {
	if !CustomSlugOK("custom_acme_docs") {
		t.Fatal("expected custom_acme_docs to be valid")
	}
	for _, bad := range []string{"", "github", "custom_", "custom-bad", "request_secret", "agents", "shell", "desktop"} {
		if CustomSlugOK(bad) {
			t.Fatalf("expected %q to be rejected", bad)
		}
	}
	vname := CustomVaultName("custom_acme_docs")
	if vname != "CUSTOM_MCP_ACME_DOCS" {
		t.Fatalf("CustomVaultName = %q", vname)
	}
	if !VaultName(vname) || !BlocksGuest(vname) || !IsCustomVaultName(vname) {
		t.Fatalf("vault name %q must be blocked from guest pull", vname)
	}
	if !CustomHeaderOK("X-API-Key") || CustomHeaderOK("Authorization") || CustomHeaderOK("Host") || CustomHeaderOK("Bad Header") {
		t.Fatal("unexpected CustomHeaderOK result")
	}
}

func TestValidateRemoteTargetRejectsSSRFShapes(t *testing.T) {
	for _, bad := range []RemoteTarget{
		{ID: "custom_a", Endpoint: "http://mcp.example.com/mcp", Auth: AuthNone},
		{ID: "custom_a", Endpoint: "https://127.0.0.1/mcp", Auth: AuthNone},
		{ID: "custom_a", Endpoint: "https://169.254.169.254/mcp", Auth: AuthNone},
		{ID: "custom_a", Endpoint: "https://[::1]/mcp", Auth: AuthNone},
		{ID: "custom_a", Endpoint: "https://mcp.example.com:8443/mcp", Auth: AuthNone},
		{ID: "custom_a", Endpoint: "https://user:pass@mcp.example.com/mcp", Auth: AuthNone},
		{ID: "custom_a", Endpoint: "https://mcp.example.com/mcp", Auth: AuthHeader, HeaderName: ""},
		{ID: "custom_a", Endpoint: "https://mcp.example.com/mcp", Auth: AuthHeader, HeaderName: "Authorization"},
		{ID: "custom_a", Endpoint: "https://mcp.example.com/mcp", Auth: "oauth2"},
	} {
		if _, err := ValidateRemoteTarget(bad); err == nil {
			t.Fatalf("expected target %+v to be rejected", bad)
		}
	}
	if _, err := ValidateRemoteTarget(RemoteTarget{ID: "custom_a", Endpoint: "https://mcp.example.com/v1/mcp", Auth: AuthHeader, HeaderName: "X-API-Key"}); err != nil {
		t.Fatalf("valid target rejected: %v", err)
	}
}

func TestRemoteRoundTripTargetAuthModesRedirectAndRedaction(t *testing.T) {
	const secret = "fixture-custom-mcp-token-xyz"
	var gotAuth string
	var gotHeader string
	srv, dial := customTLSServer(t, "mcp.acme.example", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "https://evil.example/mcp", http.StatusFound)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotHeader = r.Header.Get("X-Acme-Key")
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var msg struct {
			Method string `json:"method"`
			ID     any    `json:"id"`
		}
		_ = json.Unmarshal(raw, &msg)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-123")
		switch msg.Method {
		case "initialize":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{"tools":{}}}}`))
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"search_docs","description":"Search docs"}]}}`))
		case "tools/call":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"leaked ` + secret + `"}]}}`))
		default:
			http.Error(w, "unknown", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	rem := NewRemote()
	ctx := context.Background()

	// 1. AuthNone works without a token.
	out, err := rem.RoundTripTarget(ctx, RemoteTarget{
		ID: "custom_open", Endpoint: "https://mcp.acme.example/mcp", Auth: AuthNone,
	}, "", []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`), dial)
	if err != nil || !strings.Contains(string(out), "search_docs") || gotAuth != "" {
		t.Fatalf("AuthNone got out=%s err=%v auth=%q", out, err, gotAuth)
	}

	// 2. AuthHeader sends custom header and redacts echoed secret.
	out, err = rem.RoundTripTarget(ctx, RemoteTarget{
		ID: "custom_hdr", Endpoint: "https://mcp.acme.example/mcp", Auth: AuthHeader, HeaderName: "X-Acme-Key",
	}, secret, []byte(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search_docs"}}`), dial)
	if err != nil || gotHeader != secret || gotAuth != "" {
		t.Fatalf("AuthHeader got err=%v hdr=%q auth=%q", err, gotHeader, gotAuth)
	}
	if strings.Contains(string(out), secret) || !strings.Contains(string(out), "[redacted]") {
		t.Fatalf("secret not redacted from response: %s", out)
	}

	// 3. AuthBasic sends HTTP Basic.
	_, err = rem.RoundTripTarget(ctx, RemoteTarget{
		ID: "custom_basic", Endpoint: "https://mcp.acme.example/mcp", Auth: AuthBasic,
	}, secret, []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`), dial)
	wantBasic := "Basic " + base64.StdEncoding.EncodeToString([]byte(secret+":"))
	if err != nil || gotAuth != wantBasic {
		t.Fatalf("AuthBasic got err=%v auth=%q want=%q", err, gotAuth, wantBasic)
	}

	// 4. Redirect is refused.
	_, err = rem.RoundTripTarget(ctx, RemoteTarget{
		ID: "custom_redir", Endpoint: "https://mcp.acme.example/redirect", Auth: AuthBearer,
	}, secret, []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`), dial)
	if !errors.Is(err, ErrRedirect) {
		t.Fatalf("redirect got %v, want ErrRedirect", err)
	}

	// 5. Missing token for bearer fails with ErrNoGrant.
	_, err = rem.RoundTripTarget(ctx, RemoteTarget{
		ID: "custom_bearer", Endpoint: "https://mcp.acme.example/mcp", Auth: AuthBearer,
	}, "", []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`), dial)
	if !errors.Is(err, ErrNoGrant) {
		t.Fatalf("missing token got %v, want ErrNoGrant", err)
	}
}
