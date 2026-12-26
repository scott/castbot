package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/scott/castbot/internal/castcfg"
	"github.com/scott/castbot/internal/castcfg/modellist"
	"github.com/scott/castbot/internal/store"
)

const (
	modelBodyCap              = 8 << 20
	defaultModelHeaderTimeout = 15 * time.Second
	maxFallbackErrBody        = 64 << 10
)

var modelHTTP = newModelHTTPClient(defaultModelHeaderTimeout)

func newModelHTTPClient(headerTimeout time.Duration) *http.Client {
	if headerTimeout <= 0 {
		headerTimeout = defaultModelHeaderTimeout
	}
	dialTimeout := 10 * time.Second
	if headerTimeout < dialTimeout {
		dialTimeout = headerTimeout
	}
	return &http.Client{
		Timeout: 10 * time.Minute,
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConns:          128,
			MaxIdleConnsPerHost:   32,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: headerTimeout,
			ExpectContinueTimeout: time.Second,
			ForceAttemptHTTP2:     true,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (s *Server) modelUpstream() string {
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	return strings.TrimRight(strings.TrimSpace(s.modelProxyUpstream), "/")
}

func (s *Server) modelUpstreamFor(provider string) string {
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	if s.modelProviderUpstreams != nil {
		if raw := strings.TrimRight(strings.TrimSpace(s.modelProviderUpstreams[provider]), "/"); raw != "" {
			return raw
		}
	}
	return strings.TrimRight(strings.TrimSpace(s.modelProxyUpstream), "/")
}

func (s *Server) setModelUpstream(raw string) {
	s.modelMu.Lock()
	s.modelProxyUpstream = strings.TrimSpace(raw)
	s.modelMu.Unlock()
}

func (s *Server) setModelProviderUpstream(provider, raw string) {
	s.modelMu.Lock()
	if s.modelProviderUpstreams == nil {
		s.modelProviderUpstreams = map[string]string{}
	}
	if strings.TrimSpace(raw) == "" {
		delete(s.modelProviderUpstreams, provider)
	} else {
		s.modelProviderUpstreams[provider] = strings.TrimSpace(raw)
	}
	s.modelMu.Unlock()
}

func (s *Server) setModelHeaderTimeout(d time.Duration) {
	s.modelMu.Lock()
	s.modelHeaderTimeout = d
	s.modelMu.Unlock()
}

func (s *Server) modelClient() *http.Client {
	s.modelMu.Lock()
	custom := s.modelHeaderTimeout
	s.modelMu.Unlock()
	if custom > 0 {
		return newModelHTTPClient(custom)
	}
	return modelHTTP
}

func isRetryableModelStatus(code int) bool {
	switch code {
	case http.StatusRequestTimeout, // 408
		http.StatusTooManyRequests,     // 429
		http.StatusInternalServerError, // 500
		http.StatusBadGateway,          // 502
		http.StatusServiceUnavailable,  // 503
		http.StatusGatewayTimeout,      // 504
		529:                            // Anthropic overloaded
		return true
	default:
		return false
	}
}

type resolvedModelCandidate struct {
	model     string
	apiModel  string
	route     castcfg.ProxyProvider
	isOllama  bool
	secret    string
	base      string
	isPrimary bool
}

type bufferedFailResp struct {
	status      int
	contentType string
	body        []byte
}

func (s *Server) resolveModelCandidate(ctx context.Context, userID, model string, isPrimary bool) (resolvedModelCandidate, int, string) {
	inf, found := castcfg.InferenceFor(model)
	if !found {
		return resolvedModelCandidate{}, http.StatusNotFound, "Not found\n"
	}
	route, found := castcfg.ProxyProviderFor(inf.Key)
	if !found {
		return resolvedModelCandidate{}, http.StatusNotFound, "Not found\n"
	}
	isOllama := inf.Keyless && inf.Key == "ollama"
	if inf.Keyless && !isOllama {
		return resolvedModelCandidate{}, http.StatusNotFound, "Not found\n"
	}
	_, apiModel, ok := castcfg.APIModelID(model)
	if !ok {
		return resolvedModelCandidate{}, http.StatusNotFound, "Not found\n"
	}
	var value string
	var base string
	if isOllama {
		if up := s.modelUpstreamFor(route.Key); up != "" {
			base = up
		} else if configured, ok := modellist.OllamaBaseURL(); ok {
			base = configured
		}
		if base == "" {
			return resolvedModelCandidate{}, http.StatusServiceUnavailable, "Ollama is not configured\n"
		}
		if !ollamaUpstreamOK(base) {
			return resolvedModelCandidate{}, http.StatusBadGateway, "Model unavailable\n"
		}
	} else {
		var missing string
		_, value, missing = s.effectiveModelSecret(ctx, userID, model)
		if missing != "" || value == "" {
			return resolvedModelCandidate{}, http.StatusConflict, "No key for this model.\n"
		}
		base = strings.TrimRight(route.BaseURL, "/")
		if up := s.modelUpstreamFor(route.Key); up != "" {
			base = up
		}
		if !upstreamOK(base) {
			return resolvedModelCandidate{}, http.StatusBadGateway, "Model unavailable\n"
		}
	}
	return resolvedModelCandidate{
		model:     model,
		apiModel:  apiModel,
		route:     route,
		isOllama:  isOllama,
		secret:    value,
		base:      base,
		isPrimary: isPrimary,
	}, 0, ""
}

func (s *Server) machineModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeText(w, http.StatusMethodNotAllowed, "Method not allowed\n")
		return
	}
	userID, ok := s.machineUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), userID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	inf, found := castcfg.InferenceFor(agent.Model)
	if !found {
		writeText(w, http.StatusNotFound, "Not found\n")
		return
	}
	route, found := castcfg.ProxyProviderFor(inf.Key)
	if !found {
		writeText(w, http.StatusNotFound, "Not found\n")
		return
	}
	isOllama := inf.Keyless && inf.Key == "ollama"
	if inf.Keyless && !isOllama {
		writeText(w, http.StatusNotFound, "Not found\n")
		return
	}
	cleaned, ok := cleanProxyPath(route.Key, r.PathValue("path"))
	if !ok {
		writeText(w, http.StatusBadRequest, "Request refused\n")
		return
	}
	if !methodAllows(r.Method, route.Key, cleaned) {
		writeText(w, http.StatusBadRequest, "Request refused\n")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, modelBodyCap+1))
	if err != nil || len(body) > modelBodyCap {
		writeText(w, http.StatusRequestEntityTooLarge, "Request refused\n")
		return
	}
	_, apiModel, _ := castcfg.APIModelID(agent.Model)
	if r.Method == http.MethodPost {
		got, allowed := castcfg.ModelAllowed(agent.Model, jsonModel(body))
		if !allowed {
			writeText(w, http.StatusForbidden, "Model not allowed\n")
			return
		}
		apiModel = got
	}
	if strings.HasPrefix(cleaned, "/models/") {
		id := strings.TrimPrefix(cleaned, "/models/")
		if id != apiModel && id != agent.Model {
			writeText(w, http.StatusForbidden, "Model not allowed\n")
			return
		}
	}
	if !s.allowModelCall(agent.ID, time.Now()) {
		writeText(w, http.StatusTooManyRequests, "Slow down\n")
		return
	}
	defer s.finishModelCall(agent.ID)
	if r.Method == http.MethodPost {
		if block := s.checkModelBudget(r.Context(), userID, agent, route.Key); block != nil {
			writeBudgetExceeded(w, block)
			return
		}
	}

	if r.Method == http.MethodGet {
		cand, errStatus, errMsg := s.resolveModelCandidate(r.Context(), userID, agent.Model, true)
		if errStatus != 0 {
			writeText(w, errStatus, errMsg)
			return
		}
		s.proxyModelGET(w, r, cand, cleaned)
		return
	}

	clientIsAnthropic := cleaned == "/messages"
	clientIsResponses := cleaned == "/responses"

	chain := s.store.EffectiveModelChain(r.Context(), userID, agent)
	var candidates []resolvedModelCandidate
	primaryErrStatus := 0
	primaryErrMsg := ""
	for i, modelID := range chain {
		cand, errStatus, errMsg := s.resolveModelCandidate(r.Context(), userID, modelID, i == 0)
		if errStatus != 0 {
			if i == 0 {
				primaryErrStatus = errStatus
				primaryErrMsg = errMsg
			}
			continue
		}
		if clientIsResponses && cand.route.Key == "anthropic-api" {
			continue
		}
		candidates = append(candidates, cand)
	}
	if len(candidates) == 0 {
		if primaryErrStatus != 0 {
			writeText(w, primaryErrStatus, primaryErrMsg)
			return
		}
		writeText(w, http.StatusBadGateway, "Model unavailable\n")
		return
	}

	client := s.modelClient()
	var lastFail *bufferedFailResp
	lastReason := ""
	if !candidates[0].isPrimary && primaryErrStatus != 0 {
		lastReason = fmt.Sprintf("primary_unavailable_%d", primaryErrStatus)
	}

	for idx, cand := range candidates {
		candIsAnthropic := cand.route.Key == "anthropic-api"
		crossProtocol := (clientIsAnthropic != candIsAnthropic) && !clientIsResponses
		var candPath string
		var candBody []byte
		var wantStream bool
		if !crossProtocol {
			candPath = cleaned
			candBody = prepareModelBodyForCandidate(body, candPath, cand.model, cand.apiModel)
		} else if clientIsAnthropic && !candIsAnthropic {
			candPath = "/chat/completions"
			var terr error
			candBody, wantStream, terr = anthropicToOpenAIRequest(body, cand.model, cand.apiModel)
			if terr != nil {
				lastReason = "translate_error"
				continue
			}
		} else {
			candPath = "/messages"
			var terr error
			candBody, wantStream, terr = openAIToAnthropicRequest(body, cand.model, cand.apiModel)
			if terr != nil {
				lastReason = "translate_error"
				continue
			}
		}

		target := cand.base + candPath
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
		up, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(candBody))
		if reqErr != nil {
			cancel()
			lastReason = "request_error"
			continue
		}
		up.Header.Set("Content-Type", "application/json")
		if !crossProtocol {
			copyHeader(up.Header, r.Header, "Content-Type", 200)
			copyHeader(up.Header, r.Header, "Accept", 200)
			copyHeader(up.Header, r.Header, "x-opencode-session", 200)
		} else if wantStream {
			up.Header.Set("Accept", "text/event-stream")
		} else {
			up.Header.Set("Accept", "application/json")
		}
		if cand.route.Key == "opencode-go" && strings.TrimSpace(up.Header.Get("User-Agent")) == "" {
			up.Header.Set("User-Agent", "castbot/1.0")
		}
		if candIsAnthropic {
			version := r.Header.Get("anthropic-version")
			if version == "" || strings.ContainsAny(version, "\r\n") {
				version = "2023-06-01"
			}
			up.Header.Set("x-api-key", cand.secret)
			up.Header.Set("anthropic-version", version)
			if !crossProtocol {
				copyHeader(up.Header, r.Header, "anthropic-beta", 200)
			}
		} else if !cand.isOllama {
			up.Header.Set("Authorization", "Bearer "+cand.secret)
		}

		res, doErr := client.Do(up)
		if doErr != nil {
			cancel()
			reason := "transport_error"
			var netErr net.Error
			if errors.As(doErr, &netErr) && netErr.Timeout() {
				reason = "header_timeout"
			}
			s.logger().Info("model_proxy",
				"provider", cand.route.Key, "model", cand.model,
				"path", candPath, "status", 0, "reason", reason, "req_bytes", len(candBody),
			)
			if r.Context().Err() != nil {
				writeText(w, http.StatusBadGateway, "Model unavailable\n")
				return
			}
			lastReason = reason
			continue
		}

		if isRetryableModelStatus(res.StatusCode) && idx < len(candidates)-1 {
			errBody, _ := io.ReadAll(io.LimitReader(res.Body, maxFallbackErrBody))
			_ = res.Body.Close()
			cancel()
			errBody = redactSecretBytes(errBody, cand.secret)
			ct := safeHeaderValue(res.Header.Get("Content-Type"), cand.secret)
			lastFail = &bufferedFailResp{status: res.StatusCode, contentType: ct, body: errBody}
			lastReason = fmt.Sprintf("http_%d", res.StatusCode)
			s.logger().Info("model_proxy",
				"provider", cand.route.Key, "model", cand.model,
				"path", candPath, "status", res.StatusCode, "failover", true,
				"req_bytes", len(candBody),
			)
			continue
		}

		// Selected candidate will serve the response.
		defer res.Body.Close()
		defer cancel()

		didFallback := !cand.isPrimary
		if didFallback {
			s.recordModelFallback(userID, agent, route.Key, cand.route.Key, cand.model, idx+1, lastReason)
		}

		tracker := newModelUsageTracker(cand.route.Key, candPath, res.Header)
		var n int64

		if !crossProtocol || res.StatusCode < 200 || res.StatusCode >= 300 {
			if ct := safeHeaderValue(res.Header.Get("Content-Type"), cand.secret); ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(res.StatusCode)
			n = redactCopy(w, res.Body, cand.secret, tracker.Observe)
		} else {
			resCT := strings.ToLower(res.Header.Get("Content-Type"))
			isSSE := strings.Contains(resCT, "text/event-stream") || wantStream
			w.Header().Set("Cache-Control", "no-store")
			if isSSE {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(res.StatusCode)
				if clientIsAnthropic {
					n = streamOpenAISSEAsAnthropic(w, res.Body, cand.secret, agent.Model, tracker.Observe)
				} else {
					n = streamAnthropicSSEAsOpenAI(w, res.Body, cand.secret, agent.Model, tracker.Observe)
				}
			} else {
				rawResp, _ := io.ReadAll(io.LimitReader(res.Body, modelBodyCap))
				rawResp = redactSecretBytes(rawResp, cand.secret)
				tracker.Observe(rawResp)
				var translated []byte
				var terr error
				if clientIsAnthropic {
					translated, terr = openAIToAnthropicResponse(rawResp, agent.Model)
				} else {
					translated, terr = anthropicToOpenAIResponse(rawResp, agent.Model)
				}
				if terr != nil {
					writeText(w, http.StatusBadGateway, "Model unavailable\n")
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(res.StatusCode)
				nw, _ := w.Write(translated)
				n = int64(nw)
			}
		}

		usage, costMicro := tracker.Finish(cand.model)
		if (res.StatusCode >= 200 && res.StatusCode < 300) || usage.HasAny() {
			recCtx, recCancel := context.WithTimeout(context.Background(), 5*time.Second)
			runID, _, _ := s.store.OpenRun(recCtx, userID, agent.ID)
			_ = s.store.RecordModelUsage(recCtx, userID, store.ModelUsageInput{
				AgentID:          agent.ID,
				RunID:            runID,
				Provider:         cand.route.Key,
				Model:            cand.model,
				InputTokens:      usage.InputTokens,
				OutputTokens:     usage.OutputTokens,
				CacheReadTokens:  usage.CacheReadTokens,
				CacheWriteTokens: usage.CacheWriteTokens,
				CostMicro:        costMicro,
				Status:           res.StatusCode,
			})
			recCancel()
		}
		s.logger().Info("model_proxy",
			"provider", cand.route.Key, "model", cand.model, "fallback", didFallback,
			"path", candPath, "status", res.StatusCode,
			"req_bytes", len(candBody), "res_bytes", n,
			"in_tok", usage.InputTokens, "out_tok", usage.OutputTokens,
			"cache_read_tok", usage.CacheReadTokens, "cache_write_tok", usage.CacheWriteTokens,
			"cost_micro", costMicro,
		)
		return
	}

	if lastFail != nil {
		if lastFail.contentType != "" {
			w.Header().Set("Content-Type", lastFail.contentType)
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(lastFail.status)
		_, _ = w.Write(lastFail.body)
		return
	}
	writeText(w, http.StatusBadGateway, "Model unavailable\n")
}

func (s *Server) proxyModelGET(w http.ResponseWriter, r *http.Request, cand resolvedModelCandidate, cleaned string) {
	target := cand.base + cleaned
	if r.URL.RawQuery != "" && len(r.URL.RawQuery) <= 256 && !strings.ContainsAny(r.URL.RawQuery, "\r\n") {
		target += "?" + r.URL.RawQuery
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	up, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		writeText(w, http.StatusBadGateway, "Model unavailable\n")
		return
	}
	copyHeader(up.Header, r.Header, "Content-Type", 200)
	copyHeader(up.Header, r.Header, "Accept", 200)
	copyHeader(up.Header, r.Header, "x-opencode-session", 200)
	if cand.route.Key == "opencode-go" && strings.TrimSpace(up.Header.Get("User-Agent")) == "" {
		up.Header.Set("User-Agent", "castbot/1.0")
	}
	if cand.route.Key == "anthropic-api" {
		version := r.Header.Get("anthropic-version")
		if version == "" || strings.ContainsAny(version, "\r\n") {
			version = "2023-06-01"
		}
		up.Header.Set("x-api-key", cand.secret)
		up.Header.Set("anthropic-version", version)
		copyHeader(up.Header, r.Header, "anthropic-beta", 200)
	} else if !cand.isOllama {
		up.Header.Set("Authorization", "Bearer "+cand.secret)
	}
	res, err := s.modelClient().Do(up)
	if err != nil {
		s.logger().Info("model_proxy", "provider", cand.route.Key, "path", cleaned, "status", 0, "req_bytes", 0)
		writeText(w, http.StatusBadGateway, "Model unavailable\n")
		return
	}
	defer res.Body.Close()
	if ct := safeHeaderValue(res.Header.Get("Content-Type"), cand.secret); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(res.StatusCode)
	n := redactCopy(w, res.Body, cand.secret, nil)
	s.logger().Info("model_proxy", "provider", cand.route.Key, "path", cleaned, "status", res.StatusCode, "req_bytes", 0, "res_bytes", n)
}

func safeHeaderValue(v, secret string) string {
	if v == "" || strings.ContainsAny(v, "\r\n") {
		return ""
	}
	if secret != "" && strings.Contains(v, secret) {
		return ""
	}
	return v
}

func (s *Server) recordModelFallback(userID string, agent store.Agent, primaryProvider, fallbackProvider, fallbackModel string, attempts int, reason string) {
	s.logger().Info("model_proxy_fallback",
		"agent_id", agent.ID,
		"primary_provider", primaryProvider,
		"primary_model", agent.Model,
		"fallback_provider", fallbackProvider,
		"fallback_model", fallbackModel,
		"attempts", attempts,
		"reason", reason,
	)
	recCtx, recCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer recCancel()
	_ = s.store.RecordConnectAudit(recCtx, userID, "model.fallback", agent.ID, map[string]any{
		"primary_provider":  primaryProvider,
		"primary_model":     agent.Model,
		"fallback_provider": fallbackProvider,
		"fallback_model":    fallbackModel,
		"attempts":          attempts,
		"reason":            reason,
	})
}

const defaultModelRate = 60
const defaultModelConc = 4

func (s *Server) allowModelCall(id string, now time.Time) bool {
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	if s.modelHits == nil {
		s.modelHits = map[string][]time.Time{}
	}
	if s.modelInflight == nil {
		s.modelInflight = map[string]int{}
	}
	limit := s.modelRate
	if limit <= 0 {
		limit = defaultModelRate
	}
	conc := s.modelConc
	if conc <= 0 {
		conc = defaultModelConc
	}
	if s.modelInflight[id] >= conc {
		return false
	}
	window := s.modelWindow
	if window <= 0 {
		window = time.Minute
	}
	cut := now.Add(-window)
	if len(s.modelHits) > 1000 {
		for k, times := range s.modelHits {
			if kept := trimWindow(times, cut); len(kept) == 0 {
				delete(s.modelHits, k)
			} else {
				s.modelHits[k] = kept
			}
		}
	}
	prev := s.modelHits[id]
	kept := make([]time.Time, 0, len(prev)+1)
	for _, at := range prev {
		if at.After(cut) {
			kept = append(kept, at)
		}
	}
	if len(kept) >= limit {
		s.modelHits[id] = kept
		return false
	}
	s.modelHits[id] = append(kept, now)
	s.modelInflight[id]++
	return true
}

func (s *Server) finishModelCall(id string) {
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	if s.modelInflight[id] > 1 {
		s.modelInflight[id]--
	} else {
		delete(s.modelInflight, id)
	}
}

func methodAllows(method, provider, cleaned string) bool {
	switch cleaned {
	case "/chat/completions", "/responses":
		return method == http.MethodPost && provider != "anthropic-api"
	case "/messages":
		return method == http.MethodPost && provider == "anthropic-api"
	case "/models":
		return method == http.MethodGet
	}
	if strings.HasPrefix(cleaned, "/models/") {
		return method == http.MethodGet
	}
	return false
}

func cleanProxyPath(provider, raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.Contains(raw, "..") || strings.ContainsAny(raw, "\\\x00\r\n") {
		return "", false
	}
	cleaned := "/" + strings.Trim(raw, "/")
	if provider != "" && strings.HasPrefix(cleaned, "/"+provider+"/") {
		cleaned = strings.TrimPrefix(cleaned, "/"+provider)
	}
	switch cleaned {
	case "/v1/chat/completions", "/chat/completions":
		return "/chat/completions", true
	case "/v1/responses", "/responses":
		return "/responses", true
	case "/v1/messages", "/messages":
		return "/messages", true
	case "/v1/models", "/models":
		return "/models", true
	}
	for _, prefix := range []string{"/v1/models/", "/models/"} {
		if strings.HasPrefix(cleaned, prefix) {
			id := strings.TrimPrefix(cleaned, prefix)
			if id != "" && !strings.Contains(id, "/") && id != "." && id != ".." {
				return "/models/" + id, true
			}
		}
	}
	return "", false
}

func jsonModel(body []byte) string {
	var peek struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &peek); err != nil {
		return ""
	}
	return peek.Model
}

func upstreamOK(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

// ollamaUpstreamOK validates the administrator-configured OLLAMA_BASE_URL.
// Both http and https are allowed for local, Docker bridge, or LAN Ollama hosts,
// while rejecting credentials in the URL, query parameters, fragments, or
// traversal segments.
func ollamaUpstreamOK(raw string) bool {
	if strings.ContainsAny(raw, " \t\r\n\\\x00") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return !strings.Contains(u.Path, "..")
}

func copyHeader(dst, src http.Header, name string, limit int) {
	value := src.Get(name)
	if value == "" || strings.ContainsAny(value, "\r\n") || len(value) > limit {
		return
	}
	dst.Set(name, value)
}

func redactCopy(w http.ResponseWriter, src io.Reader, secret string, observe func([]byte)) int64 {
	flusher, _ := w.(http.Flusher)
	hold := 0
	var secretBytes, redactedBytes []byte
	if secret != "" {
		hold = len(secret) - 1
		secretBytes = []byte(secret)
		redactedBytes = []byte("[redacted]")
	}
	buf := make([]byte, 32*1024)
	var pending []byte
	var n int64
	write := func(chunk []byte) bool {
		if len(chunk) == 0 {
			return true
		}
		if observe != nil {
			observe(chunk)
		}
		nw, err := w.Write(chunk)
		n += int64(nw)
		if flusher != nil {
			flusher.Flush()
		}
		return err == nil && nw == len(chunk)
	}
	for {
		nr, err := src.Read(buf)
		if nr > 0 {
			acc := append(pending, buf[:nr]...)
			if len(secretBytes) > 0 && bytes.Contains(acc, secretBytes) {
				acc = bytes.ReplaceAll(acc, secretBytes, redactedBytes)
			}
			if err == nil && hold > 0 && len(acc) > hold {
				if !write(acc[:len(acc)-hold]) {
					return n
				}
				pending = append(pending[:0], acc[len(acc)-hold:]...)
			} else if err == nil && hold > 0 {
				pending = acc
			} else {
				pending = pending[:0]
				if !write(acc) {
					return n
				}
			}
		}
		if err != nil {
			if len(pending) > 0 && len(secretBytes) > 0 && bytes.Contains(pending, secretBytes) {
				pending = bytes.ReplaceAll(pending, secretBytes, redactedBytes)
			}
			write(pending)
			return n
		}
	}
}
