package connect

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/scott/castbot/internal/egresscontract"
)

const (
	// CustomMCPPrefix namespaces user-configured remote MCP servers so they
	// never collide with curated catalog entries or reserved names.
	CustomMCPPrefix = "custom_"
	// CustomVaultPrefix namespaces custom remote MCP credentials in the vault.
	// Any name with this prefix is blocked from guest environment pulls.
	CustomVaultPrefix = "CUSTOM_MCP_"
)

// RemoteTarget describes a user-configured remote MCP endpoint.
// Host allowlisting is pinned to Endpoint's hostname; redirects are refused.
type RemoteTarget struct {
	ID         string
	Endpoint   string
	Auth       string
	HeaderName string
}

// CustomSlugOK reports whether slug is a valid custom remote MCP server id.
// It must start with "custom_", satisfy egresscontract.KnownProvider, and not
// collide with any curated catalog entry or reserved id.
func CustomSlugOK(slug string) bool {
	slug = strings.ToLower(strings.TrimSpace(slug))
	if !strings.HasPrefix(slug, CustomMCPPrefix) || len(slug) <= len(CustomMCPPrefix) {
		return false
	}
	if !egresscontract.KnownProvider(slug) {
		return false
	}
	if _, exists := Lookup(slug); exists {
		return false
	}
	if slug == Shell || slug == RequestTool || slug == "desktop" {
		return false
	}
	return true
}

// CustomVaultName returns the blocked vault secret name for a custom MCP slug.
// Returns empty string if slug is invalid.
func CustomVaultName(slug string) string {
	slug = strings.ToLower(strings.TrimSpace(slug))
	if !CustomSlugOK(slug) {
		return ""
	}
	suffix := strings.TrimPrefix(slug, CustomMCPPrefix)
	return CustomVaultPrefix + strings.ToUpper(suffix)
}

// IsCustomVaultName reports whether name uses the blocked custom MCP vault prefix.
func IsCustomVaultName(name string) bool {
	name = strings.ToUpper(strings.TrimSpace(name))
	return strings.HasPrefix(name, CustomVaultPrefix) && len(name) > len(CustomVaultPrefix)
}

// CustomHeaderOK validates an HTTP header name used with AuthHeader.
// Hop-by-hop and control-plane headers are forbidden.
func CustomHeaderOK(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 {
		return false
	}
	low := strings.ToLower(name)
	if droppedReqHeader(low) {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

// ValidateRemoteTarget validates a custom remote MCP endpoint and auth config.
// Endpoint must be an https URL on port 443 with a non-IP hostname and no userinfo.
func ValidateRemoteTarget(target RemoteTarget) (*url.URL, error) {
	u, err := CheckPublicURL(target.Endpoint)
	if err != nil {
		return nil, errAllow
	}
	auth := strings.ToLower(strings.TrimSpace(target.Auth))
	switch auth {
	case "", AuthNone, AuthBearer, AuthBasic:
	case AuthHeader:
		if !CustomHeaderOK(target.HeaderName) {
			return nil, errBad
		}
	default:
		return nil, errBad
	}
	return u, nil
}

// DoTarget forwards one HTTPS request to a pinned RemoteTarget using the
// control-plane SSRF/IP validator, redirect refusal, and response token redaction.
func DoTarget(ctx context.Context, target RemoteTarget, token string, call Call, tr *Dial) (Result, error) {
	targetURL, err := ValidateRemoteTarget(target)
	if err != nil {
		return Result{Outcome: Code(err)}, err
	}
	authMode := strings.ToLower(strings.TrimSpace(target.Auth))
	if authMode == "" {
		authMode = AuthNone
	}
	if authMode == AuthNone {
		token = ""
	} else {
		token = VaultSecret(token)
		if strings.TrimSpace(token) == "" {
			return Result{Outcome: OutcomeNoGrant}, errNoGrant
		}
		if tokenIn(token, call.URL) || tokenIn(token, string(call.Body)) {
			return Result{Outcome: OutcomeAllow}, errAllow
		}
	}
	if !MethodOK(call.Method) {
		return Result{Outcome: OutcomeBad}, errBad
	}
	reqURL, err := CheckPublicURL(call.URL)
	if err != nil {
		return Result{Outcome: OutcomeAllow}, errAllow
	}
	pinnedHost := targetURL.Hostname()
	if !strings.EqualFold(reqURL.Hostname(), pinnedHost) {
		return Result{Outcome: OutcomeAllow}, errAllow
	}
	method := strings.ToUpper(call.Method)
	var body io.Reader
	if len(call.Body) > 0 && method != http.MethodGet && method != http.MethodHead {
		if len(call.Body) > MaxBody {
			return Result{Outcome: OutcomeBad}, errBad
		}
		body = bytes.NewReader(call.Body)
	}
	req, err := http.NewRequestWithContext(context.WithValue(ctx, customPinnedHostKey{}, pinnedHost), method, reqURL.String(), body)
	if err != nil {
		return Result{Outcome: OutcomeBad}, errBad
	}
	applyGuestHeaders(req, call.Headers, token)
	applyTargetAuth(req, authMode, target.HeaderName, token)
	client, cleanup := targetClient(pinnedHost, tr)
	if cleanup != nil {
		defer cleanup()
	}
	res, err := client.Do(req)
	if err != nil {
		if errors.Is(err, errRedirect) {
			return Result{Outcome: OutcomeRedirect}, errRedirect
		}
		if errors.Is(err, errAllow) {
			return Result{Outcome: OutcomeAllow}, errAllow
		}
		return Result{Outcome: OutcomeUpstream}, errUpstream
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return Result{Outcome: OutcomeRedirect}, errRedirect
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, RelayBody+1))
	if err != nil {
		return Result{Outcome: OutcomeUpstream}, errUpstream
	}
	if len(raw) > RelayBody {
		return Result{Outcome: OutcomeBad}, errBad
	}
	if token != "" {
		raw = []byte(Redact(token, string(raw)))
	}
	headers := relayHeaders(res.Header, token)
	return Result{Status: res.StatusCode, Type: headers["content-type"], Headers: headers, Body: raw, Outcome: OutcomeOK}, nil
}

func applyTargetAuth(req *http.Request, authMode, headerName, token string) {
	req.Header.Del("Authorization")
	req.Header.Del("Cookie")
	req.Header.Del("X-Access-Token")
	if headerName != "" {
		req.Header.Del(headerName)
	}
	if token == "" || authMode == AuthNone {
		return
	}
	switch authMode {
	case AuthBasic:
		req.SetBasicAuth(token, "")
	case AuthHeader:
		if CustomHeaderOK(headerName) {
			req.Header.Set(headerName, token)
		}
	default:
		req.Header.Set("Authorization", "Bearer "+token)
	}
}

type customPinnedHostKey struct{}

var sharedCustomRemoteTransport = &http.Transport{
	Proxy:               nil,
	MaxIdleConns:        64,
	MaxIdleConnsPerHost: 16,
	IdleConnTimeout:     60 * time.Second,
	TLSHandshakeTimeout: 10 * time.Second,
	ForceAttemptHTTP2:   true,
	TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
	DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		pinnedHost, ok := ctx.Value(customPinnedHostKey{}).(string)
		if !ok || pinnedHost == "" {
			return nil, errAllow
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, errAllow
		}
		host = strings.TrimSuffix(strings.ToLower(host), ".")
		if net.ParseIP(host) != nil || !strings.EqualFold(host, pinnedHost) {
			return nil, errAllow
		}
		return dialPublic(ctx, host, port)
	},
}

func targetClient(pinnedHost string, tr *Dial) (*http.Client, func()) {
	checkRedirect := func(req *http.Request, via []*http.Request) error {
		return errRedirect
	}
	if tr == nil || (tr.Roots == nil && tr.DialContext == nil) {
		return &http.Client{
			Transport:     sharedCustomRemoteTransport,
			Timeout:       30 * time.Second,
			CheckRedirect: checkRedirect,
		}, nil
	}
	tlsConf := &tls.Config{MinVersion: tls.VersionTLS12}
	if tr.Roots != nil {
		tlsConf.RootCAs = tr.Roots
	}
	transport := &http.Transport{
		Proxy:               nil,
		DisableKeepAlives:   true,
		IdleConnTimeout:     10 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   false,
		TLSClientConfig:     tlsConf,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, errAllow
			}
			host = strings.TrimSuffix(strings.ToLower(host), ".")
			if net.ParseIP(host) != nil || !strings.EqualFold(host, pinnedHost) {
				return nil, errAllow
			}
			if tr.DialContext != nil {
				return tr.DialContext(ctx, network, addr)
			}
			return dialPublic(ctx, host, port)
		},
	}
	return &http.Client{
		Transport:     transport,
		Timeout:       30 * time.Second,
		CheckRedirect: checkRedirect,
	}, transport.CloseIdleConnections
}

// RoundTripTarget posts one JSON-RPC message to a user-configured remote MCP
// server using pinned-host SSRF validation and response token redaction.
func (r *Remote) RoundTripTarget(ctx context.Context, target RemoteTarget, token string, msg []byte, dial *Dial) ([]byte, error) {
	target.ID = strings.ToLower(strings.TrimSpace(target.ID))
	target.Endpoint = strings.TrimSpace(target.Endpoint)
	target.Auth = strings.ToLower(strings.TrimSpace(target.Auth))
	if target.Auth == "" {
		target.Auth = AuthNone
	}
	if target.ID == "" || len(msg) == 0 || msg[0] != '{' || !json.Valid(msg) {
		return nil, errBad
	}
	if _, err := ValidateRemoteTarget(target); err != nil {
		return nil, err
	}
	if target.Auth == AuthNone {
		token = ""
	} else {
		token = strings.TrimSpace(token)
		if token == "" {
			return nil, errNoGrant
		}
	}
	keyMaterial := target.Endpoint + "|" + target.Auth + "|" + target.HeaderName + "|" + token
	key := "target:" + target.ID + ":" + hex.EncodeToString(sumToken(keyMaterial))
	gate := r.gate(key)
	var last error
	for attempt := 0; attempt < 2; attempt++ {
		gate.Lock()
		sess, err := r.ensureTarget(ctx, key, target, token, dial)
		gate.Unlock()
		if err != nil {
			return nil, err
		}
		res, err := r.postTarget(ctx, target, token, sess, msg, dial)
		if err != nil {
			return nil, err
		}
		if res.Status == http.StatusNotFound && sess.id != "" {
			r.drop(key)
			last = errUpstream
			continue
		}
		out, err := mcpPayload(res)
		if err != nil {
			return nil, err
		}
		if token != "" && bytes.Contains(out, []byte(token)) {
			return nil, errUpstream
		}
		return out, nil
	}
	if last == nil {
		last = errUpstream
	}
	return nil, last
}

// EvictTarget drops cached MCP sessions for a custom remote server id.
func (r *Remote) EvictTarget(id string) {
	prefix := "target:" + strings.ToLower(strings.TrimSpace(id)) + ":"
	r.mu.Lock()
	for k := range r.sessions {
		if strings.HasPrefix(k, prefix) {
			delete(r.sessions, k)
		}
	}
	r.mu.Unlock()
}

func (r *Remote) ensureTarget(ctx context.Context, key string, target RemoteTarget, token string, dial *Dial) (*mcpSession, error) {
	now := r.now()
	r.mu.Lock()
	sess := r.sessions[key]
	if sess != nil && now.Sub(sess.used) < r.idle {
		sess.used = now
		r.mu.Unlock()
		return sess, nil
	}
	r.mu.Unlock()
	res, err := r.postTarget(ctx, target, token, &mcpSession{proto: mcpProtocol}, initializeMessage(), dial)
	if err != nil {
		return nil, err
	}
	body, err := mcpPayload(res)
	if err != nil || rpcFailed(body) {
		return nil, errUpstream
	}
	proto := negotiatedProtocol(body)
	sid := res.Headers["mcp-session-id"]
	if sid != "" && !sessionOK(sid, token) {
		return nil, errUpstream
	}
	opened := &mcpSession{id: sid, proto: proto, used: r.now()}
	note, err := r.postTarget(ctx, target, token, opened, []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`), dial)
	if err != nil {
		return nil, err
	}
	if note.Status != http.StatusOK && note.Status != http.StatusAccepted {
		return nil, errUpstream
	}
	r.mu.Lock()
	r.sessions[key] = opened
	r.mu.Unlock()
	return opened, nil
}

func (r *Remote) postTarget(ctx context.Context, target RemoteTarget, token string, sess *mcpSession, msg []byte, dial *Dial) (Result, error) {
	proto := mcpProtocol
	headers := map[string]string{
		"Accept":               "application/json, text/event-stream",
		"Content-Type":         "application/json",
		"MCP-Protocol-Version": proto,
	}
	if sess != nil && protocolOK(sess.proto) {
		headers["MCP-Protocol-Version"] = sess.proto
	}
	if sess != nil && sess.id != "" {
		headers["Mcp-Session-Id"] = sess.id
	}
	return DoTarget(ctx, target, token, Call{
		Connection: target.ID,
		Method:     http.MethodPost,
		URL:        target.Endpoint,
		Headers:    headers,
		Body:       msg,
	}, dial)
}
