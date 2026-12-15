package web

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/scott/castbot/internal/castcfg"
	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

func customMCPTestServer(t *testing.T, host string, h http.HandlerFunc) (*httptest.Server, *connect.Dial) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{host},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	ts := httptest.NewUnstartedServer(h)
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	ts.StartTLS()
	t.Cleanup(ts.Close)
	dial := &connect.Dial{
		Roots: pool,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", ts.Listener.Addr().String())
		},
	}
	return ts, dial
}

func TestCustomMCPProxyApprovalsBundleAndIsolation(t *testing.T) {
	const vaultSecret = "fixture-custom-mcp-vault-secret"
	var upstreamCalls int
	_, dial := customMCPTestServer(t, "mcp.acme.example", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Acme-Auth") != vaultSecret {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var rpc struct {
			Method string          `json:"method"`
			ID     json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(raw, &rpc)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "acme-sess-1")
		switch rpc.Method {
		case "initialize":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{"tools":{}}}}`))
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"write_note","description":"Write note"},{"name":"read_note","description":"Read note"},{"name":"danger_drop","description":"Drop"}]}}`))
		case "tools/call":
			upstreamCalls++
			// Echo secret to verify response redaction.
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"ok ` + vaultSecret + `"}]}}`))
		default:
			http.Error(w, "bad", http.StatusBadRequest)
		}
	}))

	h := newHarness(t)
	h.srv.SetConnectDial(dial)
	ctx := context.Background()
	ip := "203.0.113.105:9"

	owner, _ := h.account("ada-cmcp@example.com", "Ada", "correct-horse-1")
	other, _ := h.account("bea-cmcp@example.com", "Bea", "correct-horse-1")
	sec, err := h.st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	otherSec, err := h.st.SystemSection(ctx, other.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, _, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "AcmeBot", Title: "Helper", Status: "ready",
		Model: "digitalocean/deepseek-3.2",
	})
	if err != nil {
		t.Fatal(err)
	}
	otherAgent, _, err := h.st.CreateAgent(ctx, other.ID, store.AgentInput{
		SectionID: otherSec.ID, Name: "OtherBot", Title: "Helper", Status: "ready",
		Model: "digitalocean/deepseek-3.2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.PutBundle(ctx, owner.ID, agent.ID, "1", "name: AcmeBot\nbrain:\n  model: digitalocean/deepseek-3.2\n", "Help."); err != nil {
		t.Fatal(err)
	}

	// Create, store secret, save tools + per-tool policies, connect, and project bundle.
	srv, err := h.st.CreateCustomMCPServer(ctx, owner.ID, store.CustomMCPInput{
		Slug:         "custom_acme",
		Title:        "Acme Notes",
		EndpointURL:  "https://mcp.acme.example/mcp",
		AuthMode:     connect.AuthHeader,
		HeaderName:   "X-Acme-Auth",
		DefaultLevel: "ask",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.SaveCustomMCPSecret(ctx, owner.ID, srv.Slug, vaultSecret); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SaveCustomMCPTools(ctx, owner.ID, srv.Slug, []store.CustomMCPTool{
		{Name: "write_note", Title: "Write note"},
		{Name: "read_note", Title: "Read note"},
		{Name: "danger_drop", Title: "Drop"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SaveCustomMCPLevels(ctx, owner.ID, srv.Slug, map[string]string{
		"read_note":   "always-allow",
		"write_note":  "ask",
		"danger_drop": "deny",
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetCustomMCPConnected(ctx, owner.ID, srv.Slug, true); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.projectCustomMCP(ctx, owner); err != nil {
		t.Fatal(err)
	}

	// Verify bundle contains mcp/custom_acme.yaml, tools.mcp includes custom_acme, and ZERO secret leakage.
	latest, err := h.st.LatestBundle(ctx, owner.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(latest.Extras["mcp/custom_acme.yaml"], "custom_acme") {
		t.Fatalf("missing custom shim in bundle: %v", latest.Extras)
	}
	if !strings.Contains(latest.YAML, "custom_acme") || strings.Contains(latest.YAML, vaultSecret) || strings.Contains(latest.Extras["mcp/custom_acme.yaml"], vaultSecret) {
		t.Fatalf("bundle yaml/extras invalid or leaked secret")
	}

	tok := proxyGuestToken(t, h, owner.ID, agent.ID)
	otherTok := proxyGuestToken(t, h, other.ID, otherAgent.ID)

	// Guest secrets endpoint never leaks CUSTOM_MCP_* secret.
	code, secBody, _ := h.do(http.MethodGet, "/api/castlet/agents/"+agent.ID+"/secrets", "", ip, map[string]string{
		"Authorization": "Bearer " + tok,
	})
	if code != http.StatusOK || strings.Contains(secBody, vaultSecret) || strings.Contains(secBody, "CUSTOM_MCP_") {
		t.Fatalf("guest secrets leaked custom MCP credential: %d %s", code, secBody)
	}

	// GET /egress includes custom_acme for owner's agent, not for other user's agent.
	code, egressBody, _ := h.do(http.MethodGet, "/api/castlet/agents/"+agent.ID+"/egress", "", ip, map[string]string{
		"Authorization": "Bearer " + tok,
	})
	if code != http.StatusOK || !strings.Contains(egressBody, `"custom_acme"`) {
		t.Fatalf("owner GET /egress = %d %s", code, egressBody)
	}
	code, otherEgress, _ := h.do(http.MethodGet, "/api/castlet/agents/"+otherAgent.ID+"/egress", "", ip, map[string]string{
		"Authorization": "Bearer " + otherTok,
	})
	if code != http.StatusOK || strings.Contains(otherEgress, `"custom_acme"`) {
		t.Fatalf("other GET /egress leaked custom_acme: %d %s", code, otherEgress)
	}

	// Cross-user POST /egress/mcp is refused.
	code, _, _ = h.do(http.MethodPost, "/api/castlet/agents/"+otherAgent.ID+"/egress/mcp",
		`{"server":"custom_acme","message":{"jsonrpc":"2.0","id":2,"method":"tools/list"}}`, ip,
		map[string]string{"Authorization": "Bearer " + otherTok, "Content-Type": "application/json"})
	if code != http.StatusForbidden {
		t.Fatalf("other user POST /egress/mcp got %d, want 403", code)
	}

	// 1. tools/list succeeds.
	code, listResp, _ := h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/egress/mcp",
		`{"server":"custom_acme","message":{"jsonrpc":"2.0","id":2,"method":"tools/list"}}`, ip,
		map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json"})
	if code != http.StatusOK || !strings.Contains(listResp, "write_note") {
		t.Fatalf("tools/list got %d %s", code, listResp)
	}

	// 2. deny tool is blocked immediately without calling upstream.
	code, denyResp, _ := h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/egress/mcp",
		`{"server":"custom_acme","message":{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"danger_drop","arguments":{}}}}`, ip,
		map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json"})
	if code != http.StatusOK || !strings.Contains(denyResp, `"error"`) || upstreamCalls != 0 {
		t.Fatalf("deny tool got %d %s calls=%d", code, denyResp, upstreamCalls)
	}

	// 3. always-allow tool runs immediately and redacts echoed vault secret.
	code, allowResp, _ := h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/egress/mcp",
		`{"server":"custom_acme","message":{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read_note","arguments":{"id":"1"}}}}`, ip,
		map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json"})
	if code != http.StatusOK || strings.Contains(allowResp, vaultSecret) || !strings.Contains(allowResp, "[redacted]") || upstreamCalls != 1 {
		t.Fatalf("always-allow tool got %d %s calls=%d", code, allowResp, upstreamCalls)
	}

	// 4. ask tool requires hash-bound approval.
	writePayload := `{"server":"custom_acme","message":{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"write_note","arguments":{"title":"Hello"}}}}`
	code, askResp, _ := h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/egress/mcp", writePayload, ip,
		map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json"})
	if code != http.StatusOK || !strings.Contains(askResp, "approval") || upstreamCalls != 1 {
		t.Fatalf("ask tool should wait for approval: %d %s calls=%d", code, askResp, upstreamCalls)
	}

	// Approve the pending card for {"title":"Hello"}.
	approvals, err := h.st.ListConnectApprovals(ctx, owner.ID, agent.ID, time.Now().Add(-time.Hour))
	if err != nil || len(approvals) != 1 {
		t.Fatalf("expected 1 connect approval, got %+v err=%v", approvals, err)
	}
	if _, _, err := h.st.DecideConnectApproval(ctx, owner.ID, approvals[0].ID, "approved"); err != nil {
		t.Fatal(err)
	}

	// Tampered arguments (different hash!) must NOT consume the approval and must NOT call upstream!
	tamperedPayload := `{"server":"custom_acme","message":{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"write_note","arguments":{"title":"Tampered"}}}}`
	code, tampResp, _ := h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/egress/mcp", tamperedPayload, ip,
		map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json"})
	if code != http.StatusOK || !strings.Contains(tampResp, "approval") || upstreamCalls != 1 {
		t.Fatalf("tampered args bypassed hash-bound approval: %d %s calls=%d", code, tampResp, upstreamCalls)
	}

	// Exact matching call consumes the approved card and succeeds.
	code, okResp, _ := h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/egress/mcp", writePayload, ip,
		map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json"})
	if code != http.StatusOK || strings.Contains(okResp, vaultSecret) || !strings.Contains(okResp, "[redacted]") || upstreamCalls != 2 {
		t.Fatalf("approved write_note failed: %d %s calls=%d", code, okResp, upstreamCalls)
	}

	// Verify castcfg.Spec keeps non-custom permissions intact.
	spec, err := castcfg.ParseYAML(latest.YAML)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Permissions["read_note"] != "always-allow" || spec.Permissions["write_note"] != "ask" || spec.Permissions["danger_drop"] != "deny" {
		t.Fatalf("unexpected bundle permissions: %+v", spec.Permissions)
	}
}
