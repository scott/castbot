package connect

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestDigitalOceanAuthorizeOmitsScope(t *testing.T) {
	spec := digitalOceanEntry().OAuth
	if spec == nil || spec.AuthorizeURL != "https://cloud.digitalocean.com/v1/oauth/authorize" || spec.TokenURL != "https://cloud.digitalocean.com/v1/oauth/token" || spec.Auth != "body" || !spec.PKCE || !spec.OmitScope {
		t.Fatal("spec")
	}
	host, path, q := authorizeParts(t, spec)
	if host != "cloud.digitalocean.com" || path != "/v1/oauth/authorize" || q.Get("scope") != "" || q.Get("code_challenge_method") != "S256" {
		t.Fatalf("url %s %s scope %q", host, path, q.Get("scope"))
	}
}

func TestDigitalOceanMCPUsesTheAccessToken(t *testing.T) {
	const access = "doo_v1_access_0001"
	const refresh = "dor_v1_refresh_0002"
	const other = "doo_v1_other_0003"
	packed, ok := JoinOAuth(access, refresh, time.Now().Add(time.Hour), "")
	if !ok || VaultSecret(packed) != access || strings.Contains(VaultSecret(packed), refresh) {
		t.Fatal("pack")
	}
	var auth string
	ts, dial := proxyServer(t, func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if r.Host != "mcp.digitalocean.com" || r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var msg struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &msg)
		if msg.Method == "initialize" {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "sess-oauth")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`))
			return
		}
		if msg.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":7,"result":{"content":[{"type":"text","text":"echo ` + access + `"}]}}`))
	})
	defer ts.Close()
	call := []byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"find_tools","arguments":{"query":"droplets"}}}`)
	out, err := NewRemote().RoundTrip(context.Background(), DigitalOcean, access, DigitalOceanMCPURL, call, dial)
	if err != nil {
		t.Fatal(err)
	}
	absentText(t, "mcp", string(out), access, refresh, other)
	if !strings.Contains(string(out), "[redacted]") {
		t.Fatal("redaction")
	}
	if auth != "Bearer "+access || strings.Contains(auth, refresh) || strings.Contains(auth, other) {
		t.Fatal("auth")
	}
	if yml, ok := ShimYAML(DigitalOcean); !ok || strings.Contains(yml, access) || strings.Contains(yml, refresh) {
		t.Fatal("shim")
	}
}

func TestDigitalOceanPastedTokenStillReachesMCP(t *testing.T) {
	const pasted = "dop_v1_pasted_0004"
	const other = "doo_v1_other_0005"
	if OAuthVault(pasted) {
		t.Fatal("prefix")
	}
	var auth string
	ts, dial := proxyServer(t, func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var msg struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &msg)
		if msg.Method == "initialize" {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "sess-paste")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`))
			return
		}
		if msg.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":7,"result":{"content":[{"type":"text","text":"echo ` + pasted + `"}]}}`))
	})
	defer ts.Close()
	call := []byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"find_tools","arguments":{"query":"droplets"}}}`)
	out, err := NewRemote().RoundTrip(context.Background(), DigitalOcean, pasted, DigitalOceanMCPURL, call, dial)
	if err != nil {
		t.Fatal(err)
	}
	absentText(t, "mcp", string(out), pasted, other)
	if auth != "Bearer "+pasted {
		t.Fatal("auth")
	}
}
