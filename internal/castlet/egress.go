package castlet

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/scott/castbot/internal/agentskill"
	"github.com/scott/castbot/internal/chattool"
	"github.com/scott/castbot/internal/docstool"
	"github.com/scott/castbot/internal/egresscontract"
	"github.com/scott/castbot/internal/grouptool"
	"github.com/scott/castbot/internal/machinetool"
	"github.com/scott/castbot/internal/memorytool"
	"github.com/scott/castbot/internal/pagetool"
	"github.com/scott/castbot/internal/routinetool"
	"github.com/scott/castbot/internal/selftool"
	"github.com/scott/castbot/internal/settingstool"
)

const (
	egressCacheTTL   = 5 * time.Second
	egressStatusWait = 2 * time.Second
	egressCallWait   = 60 * time.Second
	egressSecretWait = 61 * time.Minute
)

var secretShape = regexp.MustCompile(`(?i)(?:ghp_|github_pat_|gho_|dop_v1_|doo_|sk-)[A-Za-z0-9_\-]{8,}`)

// LoopbackAddr accepts only 127.0.0.1 with a port. Any other host is rejected
// so the egress cannot be bound on a reachable interface.
func LoopbackAddr(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "127.0.0.1:8090"
	}
	host, port, err := net.SplitHostPort(raw)
	if err != nil || host != "127.0.0.1" {
		return "", errors.New("egress must listen on 127.0.0.1")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", errors.New("egress must listen on 127.0.0.1")
	}
	return "127.0.0.1:" + strconv.Itoa(n), nil
}

// ServeEgress is the loopback API the guest stubs call. It does not check
// the machine token. The host does, when a call is actually forwarded.
// Requests must arrive from a loopback peer with a literal loopback Host header
// and no browser cross-origin headers. DesktopUser peers are always refused,
// and privileged MCP routes require a runtime peer on real TCP sockets.
func (s *Supervisor) ServeEgress(w http.ResponseWriter, r *http.Request) {
	if !requestFromLoopback(r) || !egressHostAllowed(r.Host) || hasBrowserOriginHeaders(r) || isDesktopPeer(r) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case r.URL.Path == "/status" && r.Method == http.MethodGet:
		s.writeEgressStatus(w, r)
	case r.URL.Path == "/http" && r.Method == http.MethodPost:
		if !isJSONContentType(r) {
			writeFailure(w, http.StatusUnsupportedMediaType, "bad_request")
			return
		}
		s.egressHTTP(w, r)
	case r.URL.Path == "/mcp" && r.Method == http.MethodPost:
		if !s.egressRuntimePeer(r) {
			http.NotFound(w, r)
			return
		}
		if !isJSONContentType(r) {
			writeFailure(w, http.StatusUnsupportedMediaType, "bad_request")
			return
		}
		s.egressMCP(w, r)
	case r.URL.Path == "/secret-request" && r.Method == http.MethodPost:
		if !s.egressRuntimePeer(r) {
			http.NotFound(w, r)
			return
		}
		if !isJSONContentType(r) {
			writeFailure(w, http.StatusUnsupportedMediaType, "bad_request")
			return
		}
		s.egressSecret(w, r)
	case r.URL.Path == "/agents" && r.Method == http.MethodPost:
		if !s.egressRuntimePeer(r) {
			http.NotFound(w, r)
			return
		}
		if !isJSONContentType(r) {
			writeFailure(w, http.StatusUnsupportedMediaType, "bad_request")
			return
		}
		s.egressAgents(w, r)
	case r.URL.Path == "/desktop-handback" && r.Method == http.MethodPost:
		if !s.egressRuntimePeer(r) {
			http.NotFound(w, r)
			return
		}
		if !isJSONContentType(r) {
			writeFailure(w, http.StatusUnsupportedMediaType, "bad_request")
			return
		}
		s.egressDesktopHandback(w, r)
	case r.URL.Path == "/desktop-call" && r.Method == http.MethodPost:
		if !s.egressRuntimePeer(r) {
			http.NotFound(w, r)
			return
		}
		if !isJSONContentType(r) {
			writeFailure(w, http.StatusUnsupportedMediaType, "bad_request")
			return
		}
		s.egressDesktopCall(w, r)
	case strings.HasPrefix(r.URL.Path, "/git/"):
		s.egressRaw(w, r, "/git/")
	case strings.HasPrefix(r.URL.Path, "/upstream/"):
		s.egressRaw(w, r, "/upstream/")
	case strings.HasPrefix(r.URL.Path, "/model/"):
		s.egressModel(w, r)
	default:
		http.NotFound(w, r)
	}
}

func requestFromLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// egressHostAllowed accepts only literal loopback IP Host headers (with optional port)
// to prevent DNS rebinding from untrusted browser origins.
func egressHostAllowed(rawHost string) bool {
	rawHost = strings.TrimSpace(rawHost)
	if rawHost == "" {
		return false
	}
	host := rawHost
	if h, port, err := net.SplitHostPort(rawHost); err == nil {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return false
		}
		host = h
	} else if strings.HasPrefix(rawHost, "[") && strings.HasSuffix(rawHost, "]") {
		host = rawHost[1 : len(rawHost)-1]
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// hasBrowserOriginHeaders rejects requests carrying browser fetch or navigation headers
// that legitimate guest CLI and MCP wrappers never set.
func hasBrowserOriginHeaders(r *http.Request) bool {
	for _, hdr := range []string{"Origin", "Sec-Fetch-Site", "Sec-Fetch-Mode", "Sec-Fetch-Dest", "Referer"} {
		if strings.TrimSpace(r.Header.Get(hdr)) != "" {
			return true
		}
	}
	return false
}

// isJSONContentType requires an explicit application/json Content-Type so browsers
// cannot send CORS-safelisted simple POST requests to JSON egress endpoints.
func isJSONContentType(r *http.Request) bool {
	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if ct == "" {
		return false
	}
	mt, _, err := mime.ParseMediaType(ct)
	return err == nil && strings.EqualFold(mt, "application/json")
}

func (s *Supervisor) writeEgressStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.egressStatus(r.Context()))
}

func (s *Supervisor) egressStatus(ctx context.Context) egresscontract.Status {
	s.mu.Lock()
	if !s.egressAt.IsZero() && time.Since(s.egressAt) < egressCacheTTL {
		view := s.egressView
		s.mu.Unlock()
		return view
	}
	token := s.token
	s.mu.Unlock()
	if token == "" || strings.TrimSpace(s.cfg.ControlURL) == "" {
		return egresscontract.Status{Providers: []string{}}.Normalize()
	}
	view := s.fetchEgressStatus(ctx, token)
	s.mu.Lock()
	s.egressView = view
	s.egressAt = time.Now()
	s.mu.Unlock()
	return view
}

func (s *Supervisor) fetchEgressStatus(ctx context.Context, token string) egresscontract.Status {
	disabled := egresscontract.Status{Providers: []string{}}.Normalize()
	ctx, cancel := context.WithTimeout(ctx, egressStatusWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.api("/egress"), nil)
	if err != nil {
		return disabled
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	client, err := s.egressClient(egressStatusWait)
	if err != nil {
		return disabled
	}
	res, err := client.Do(req)
	if err != nil {
		return disabled
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 4096))
	if err != nil || res.StatusCode != http.StatusOK {
		return disabled
	}
	var st egresscontract.Status
	if err := json.Unmarshal(body, &st); err != nil {
		return disabled
	}
	return st.Normalize()
}

func (s *Supervisor) egressHTTP(w http.ResponseWriter, r *http.Request) {
	var fwd egresscontract.Forward
	if err := json.NewDecoder(io.LimitReader(r.Body, egresscontract.BodyCap+1)).Decode(&fwd); err != nil {
		writeFailure(w, http.StatusBadRequest, "bad_request")
		return
	}
	fwd, ok := validateForward(fwd)
	if !ok {
		writeFailure(w, http.StatusBadRequest, "bad_request")
		return
	}
	if !s.egressStatus(r.Context()).Has(fwd.Provider) {
		writeFailure(w, http.StatusForbidden, "not_connected")
		return
	}
	code, body, err := s.postEgress(r.Context(), "/egress/http", fwd, egressCallWait)
	if err != nil {
		writeFailure(w, http.StatusBadGateway, "not_connected")
		return
	}
	s.writeForwardJSON(w, code, body)
}

func (s *Supervisor) egressRaw(w http.ResponseWriter, r *http.Request, prefix string) {
	provider, upPath, ok := splitRaw(prefix, r.URL.Path)
	if !ok || len(r.URL.RawQuery) > 4096 {
		writePlain(w, http.StatusBadRequest, egresscontract.Rejected)
		return
	}
	if !s.egressStatus(r.Context()).Has(provider) {
		writePlain(w, http.StatusForbidden, egresscontract.NotConnected)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, egresscontract.BodyCap+1))
	if err != nil || len(body) > egresscontract.BodyCap {
		writePlain(w, http.StatusRequestEntityTooLarge, egresscontract.Rejected)
		return
	}
	fwd := egresscontract.Forward{
		Provider:   provider,
		Method:     r.Method,
		Path:       upPath,
		Query:      r.URL.RawQuery,
		Headers:    filterHeaderMap(flattenHeaders(r.Header)),
		ApprovalID: cleanApproval(r.Header.Get("X-Castbot-Approval")),
	}
	fwd, ok = validateForward(fwd)
	if !ok {
		writePlain(w, http.StatusBadRequest, egresscontract.Rejected)
		return
	}
	if len(body) > 0 {
		fwd.BodyB64 = base64.StdEncoding.EncodeToString(body)
	}
	suffix := "/egress/http"
	if prefix == "/git/" {
		suffix = "/egress/git"
	}
	code, raw, err := s.postEgress(r.Context(), suffix, fwd, egressCallWait)
	if err != nil {
		writePlain(w, http.StatusBadGateway, egresscontract.NotConnected)
		return
	}
	if code != http.StatusOK {
		writePlain(w, http.StatusForbidden, failureMessage(raw))
		return
	}
	var result egresscontract.ForwardResult
	if err := json.Unmarshal(raw, &result); err != nil {
		writePlain(w, http.StatusBadGateway, egresscontract.Rejected)
		return
	}
	writeRelay(w, result)
}

func (s *Supervisor) egressMCP(w http.ResponseWriter, r *http.Request) {
	var call egresscontract.MCPCall
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&call); err != nil {
		writeFailure(w, http.StatusBadRequest, "bad_request")
		return
	}
	if !egresscontract.KnownProvider(call.Server) {
		writeFailure(w, http.StatusBadRequest, "bad_request")
		return
	}
	if len(call.Message) == 0 || call.Message[0] != '{' {
		writeFailure(w, http.StatusBadRequest, "bad_request")
		return
	}
	if !s.egressStatus(r.Context()).Has(call.Server) {
		writeFailure(w, http.StatusForbidden, "not_connected")
		return
	}
	code, body, err := s.postEgress(r.Context(), "/egress/mcp", call, egressCallWait)
	if err != nil || code != http.StatusOK {
		errCode := "not_connected"
		if code == http.StatusForbidden {
			errCode = failureCode(body)
		}
		writeFailure(w, http.StatusForbidden, errCode)
		return
	}
	var result egresscontract.MCPResult
	if err := json.Unmarshal(body, &result); err != nil || len(result.Message) == 0 || result.Message[0] != '{' {
		writeFailure(w, http.StatusBadGateway, "bad_request")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(egresscontract.MCPResult{Message: result.Message})
}

func (s *Supervisor) egressSecret(w http.ResponseWriter, r *http.Request) {
	var call egresscontract.SecretCall
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&call); err != nil {
		writeFailure(w, http.StatusBadRequest, "bad_request")
		return
	}
	call.Reason = scrubReason(call.Reason)
	call.Label = scrubReason(call.Label)
	action := strings.ToLower(strings.TrimSpace(call.Action))
	if action == "" {
		action = "save"
	}
	if action != "save" && action != "delete" {
		writeFailure(w, http.StatusBadRequest, "bad_request")
		return
	}
	call.Action = action
	name := strings.ToUpper(strings.TrimSpace(call.Name))
	connection := strings.ToLower(strings.TrimSpace(call.Connection))
	switch {
	case action == "delete":
		if !egresscontract.EnvName(name) {
			writeFailure(w, http.StatusBadRequest, "bad_request")
			return
		}
		call.Connection = ""
		call.Name = name
	case egresscontract.KnownProvider(connection):
		call.Connection = connection
		if !validSecretName(call.Name) {
			call.Name = ""
		}
	case connection == "" && egresscontract.EnvName(name):
		call.Connection = ""
		call.Name = name
	default:
		writeFailure(w, http.StatusBadRequest, "bad_request")
		return
	}
	// The card is how a provider becomes connected, so it is forwarded
	// whenever the proxy is enabled, including an empty provider list
	// and a list that names only the other provider. HTTP, git, and MCP
	// stay gated on Has. A disabled proxy, including a missing route,
	// returns here and does not wait out the card timeout.
	if !s.egressStatus(r.Context()).Enabled {
		writeFailure(w, http.StatusForbidden, "not_connected")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), egressSecretWait)
	defer cancel()
	code, body, err := s.postEgress(ctx, "/egress/secret-request", call, egressSecretWait)
	if err != nil || code != http.StatusOK {
		errCode := "not_connected"
		if code == http.StatusForbidden {
			errCode = failureCode(body)
		}
		writeFailure(w, http.StatusForbidden, errCode)
		return
	}
	var result egresscontract.SecretResult
	if err := json.Unmarshal(body, &result); err != nil || !egresscontract.KnownSecretResult(result.Result) {
		writeFailure(w, http.StatusBadGateway, "bad_request")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(egresscontract.SecretResult{Result: result.Result})
}

// egressAgents forwards the agent, routine, account read, group, machine, chat, settings, and page tools.
// It is not a connection, so it does not check whether a provider is connected.
// read_page may return up to 40 KiB. Every other tool still stops at 8000 bytes.
func (s *Supervisor) egressAgents(w http.ResponseWriter, r *http.Request) {
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&call); err != nil {
		writeAgentReply(w, egresscontract.Rejected, true)
		return
	}
	switch call.Name {
	case agentskill.ToolCreate, agentskill.ToolList, routinetool.ToolList, routinetool.ToolCreate, routinetool.ToolUpdate, routinetool.ToolDelete, routinetool.ToolRun:
	default:
		if !selftool.Known(call.Name) && !grouptool.Known(call.Name) && !machinetool.Known(call.Name) && !chattool.Known(call.Name) && !settingstool.Known(call.Name) && !pagetool.Known(call.Name) && !docstool.Known(call.Name) && !memorytool.Known(call.Name) {
			writeAgentReply(w, egresscontract.Rejected, true)
			return
		}
	}
	code, body, err := s.postEgress(r.Context(), "/agents", call, egressCallWait)
	if err != nil {
		writeAgentReply(w, egresscontract.NotConnected, true)
		return
	}
	if code != http.StatusOK {
		writeAgentReply(w, egresscontract.Rejected, true)
		return
	}
	var result struct {
		Text  string `json:"text"`
		Error bool   `json:"error"`
	}
	limit := 8000
	if call.Name == pagetool.ToolRead {
		limit = pagetool.ReadCap
	} else if call.Name == docstool.ToolRead {
		limit = docstool.ReadCap
	} else if call.Name == memorytool.ToolReadKnowledge {
		limit = memorytool.ReadCap
	}
	if err := json.Unmarshal(body, &result); err != nil || strings.TrimSpace(result.Text) == "" || len(result.Text) > limit {
		writeAgentReply(w, egresscontract.Rejected, true)
		return
	}
	writeAgentReply(w, result.Text, result.Error)
}

// egressDesktopHandback tells the control plane the person has the computer.
// The body is empty. A page address is not forwarded.
func (s *Supervisor) egressDesktopHandback(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 4096))
	code, _, err := s.postEgress(r.Context(), "/desktop/handback", map[string]any{}, 15*time.Second)
	if err != nil || code != http.StatusOK {
		writeFailure(w, http.StatusBadGateway, "not_connected")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, `{"ok":true}`)
}

func writeAgentReply(w http.ResponseWriter, text string, failed bool) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"text": text, "error": failed})
}

func (s *Supervisor) postEgress(ctx context.Context, suffix string, payload any, timeout time.Duration) (int, []byte, error) {
	s.mu.Lock()
	token := s.token
	s.mu.Unlock()
	if token == "" {
		return 0, nil, errors.New("egress unavailable")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, errors.New("egress unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.api(suffix), bytes.NewReader(raw))
	if err != nil {
		return 0, nil, errors.New("egress unavailable")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	client, err := s.egressClient(timeout)
	if err != nil {
		return 0, nil, errors.New("egress unavailable")
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, errors.New("egress unavailable")
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, egresscontract.BodyCap+1))
	if err != nil || len(body) > egresscontract.BodyCap {
		return 0, nil, errors.New("egress unavailable")
	}
	return res.StatusCode, body, nil
}

func (s *Supervisor) writeForwardJSON(w http.ResponseWriter, code int, body []byte) {
	if code != http.StatusOK {
		errCode := "not_connected"
		if code == http.StatusForbidden {
			errCode = failureCode(body)
		}
		writeFailure(w, http.StatusForbidden, errCode)
		return
	}
	var result egresscontract.ForwardResult
	if err := json.Unmarshal(body, &result); err != nil {
		writeFailure(w, http.StatusBadGateway, "bad_request")
		return
	}
	if result.Status >= 300 && result.Status < 400 {
		writeFailure(w, http.StatusBadGateway, "redirect_refused")
		return
	}
	if _, err := decodeBody(result.BodyB64); err != nil {
		writeFailure(w, http.StatusBadGateway, "bad_request")
		return
	}
	result.Headers = filterRelayHeaders(result.Headers)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func (s *Supervisor) egressClient(timeout time.Duration) (*http.Client, error) {
	transport, err := s.sharedTransport(false)
	if err != nil {
		return nil, errors.New("egress unavailable")
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

func validateForward(fwd egresscontract.Forward) (egresscontract.Forward, bool) {
	if !egresscontract.KnownProvider(fwd.Provider) {
		return fwd, false
	}
	fwd.Method = strings.ToUpper(strings.TrimSpace(fwd.Method))
	switch fwd.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return fwd, false
	}
	cleaned, ok := cleanForwardPath(fwd.Path)
	if !ok {
		return fwd, false
	}
	fwd.Path = cleaned
	if len(fwd.Query) > 4096 || strings.ContainsAny(fwd.Query, "\r\n") {
		return fwd, false
	}
	fwd.Headers = filterHeaderMap(fwd.Headers)
	fwd.ApprovalID = cleanApproval(fwd.ApprovalID)
	if fwd.BodyB64 != "" {
		if _, err := decodeBody(fwd.BodyB64); err != nil {
			return fwd, false
		}
	}
	return fwd, true
}

func cleanForwardPath(p string) (string, bool) {
	if p == "" || !strings.HasPrefix(p, "/") || len(p) > 2048 {
		return "", false
	}
	lower := strings.ToLower(p)
	if strings.Contains(p, "..") || strings.Contains(p, "://") || strings.ContainsAny(p, "\\\x00\r\n") ||
		strings.Contains(lower, "%2e") || strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
		return "", false
	}
	cleaned := path.Clean(p)
	if !strings.HasPrefix(cleaned, "/") || strings.Contains(cleaned, "..") {
		return "", false
	}
	return cleaned, true
}

func cleanApproval(id string) string {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 80 {
		return ""
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return ""
	}
	return id
}

func flattenHeaders(h http.Header) map[string]string {
	out := map[string]string{}
	for key, vals := range h {
		out[key] = strings.Join(vals, ", ")
	}
	return out
}

func filterHeaderMap(in map[string]string) map[string]string {
	out := map[string]string{}
	if len(in) > 40 {
		return out
	}
	for key, val := range in {
		key = strings.ToLower(strings.TrimSpace(key))
		if key == "" || droppedHeader(key) || len(val) > 4096 || strings.ContainsAny(val, "\r\n") {
			continue
		}
		out[key] = val
	}
	return out
}

func droppedHeader(key string) bool {
	switch key {
	case "authorization", "proxy-authorization", "cookie", "set-cookie",
		"x-cast-authorization", "x-castbot-approval", "host", "connection",
		"transfer-encoding", "content-length", "trailer", "upgrade",
		"keep-alive", "te", "proxy-connection", "accept-encoding":
		return true
	default:
		return false
	}
}

func filterRelayHeaders(in map[string]string) map[string]string {
	out := map[string]string{}
	for key, val := range in {
		if allowRelayHeader(key) && !strings.ContainsAny(val, "\r\n") && len(val) <= 4096 {
			out[strings.ToLower(key)] = val
		}
	}
	if out == nil {
		out = map[string]string{}
	}
	return out
}

func allowRelayHeader(key string) bool {
	key = strings.ToLower(key)
	switch key {
	case "content-type", "cache-control", "etag", "content-disposition":
		return true
	default:
		return strings.HasPrefix(key, "x-git-")
	}
}

func decodeBody(b64 string) ([]byte, error) {
	if b64 == "" {
		return nil, nil
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) > egresscontract.BodyCap {
		return nil, errors.New("egress body")
	}
	return raw, nil
}

func writeRelay(w http.ResponseWriter, result egresscontract.ForwardResult) {
	if result.Status < 100 || result.Status > 599 {
		writePlain(w, http.StatusBadGateway, egresscontract.Rejected)
		return
	}
	if result.Status >= 300 && result.Status < 400 {
		writePlain(w, http.StatusBadGateway, egresscontract.RedirectRefused)
		return
	}
	body, err := decodeBody(result.BodyB64)
	if err != nil {
		writePlain(w, http.StatusBadGateway, egresscontract.Rejected)
		return
	}
	for key, val := range filterRelayHeaders(result.Headers) {
		w.Header().Set(key, val)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(result.Status)
	_, _ = w.Write(body)
}

func writeFailure(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(egresscontract.Failure{
		Error:   code,
		Message: egresscontract.SafeMessage(code),
	})
}

func writePlain(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, msg+"\n")
}

func failureCode(body []byte) string {
	var fail egresscontract.Failure
	if err := json.Unmarshal(body, &fail); err != nil || fail.Error == "" {
		return "not_connected"
	}
	switch fail.Error {
	case "not_connected", "approval_required", "redirect_refused", "bad_request", "reconnect":
		return fail.Error
	default:
		return "not_connected"
	}
}

func failureMessage(body []byte) string {
	return egresscontract.SafeMessage(failureCode(body))
}

func splitRaw(prefix, full string) (string, string, bool) {
	if !strings.HasPrefix(full, prefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(full, prefix)
	provider, tail, found := strings.Cut(rest, "/")
	if !egresscontract.KnownProvider(provider) {
		return "", "", false
	}
	if !found || tail == "" {
		return provider, "/", true
	}
	return provider, "/" + tail, true
}

func scrubReason(reason string) string {
	reason = strings.TrimSpace(secretShape.ReplaceAllString(reason, "[redacted]"))
	runes := []rune(reason)
	if len(runes) > 500 {
		reason = string(runes[:500])
	}
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == 0 {
			return ' '
		}
		return r
	}, reason)
}

func validSecretName(name string) bool {
	if len(name) > 64 {
		return false
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}
