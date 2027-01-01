package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/scott/castbot/internal/desksock"
	"github.com/scott/castbot/internal/runtime"
)

const (
	// maxWorkspaceList bounds GET /castlet/files. A coding checkout can list
	// tens of thousands of names. Reading only 1 MiB cut the JSON, so the
	// copy stopped before any file moved.
	maxWorkspaceList = 64 << 20

	archiveLimitHeader   = "X-Castbot-Archive-Limit"
	archivePartialHeader = "X-Castbot-Archive-Partial"
	archiveFinalHeader   = "X-Castbot-Archive-Final"
)

// castletClient talks to a guest castlet HTTP and WebSocket endpoint.
// Host implementations configure edge validation, header injection, and
// optional HTTP/WebSocket clients without duplicating guest protocol code.
type castletClient struct {
	edge         *http.Client
	stream       *http.Client
	long         *http.Client
	interval     time.Duration
	retryFor     time.Duration
	validateEdge func(endpoint string) error
	edgeHeaders  func(h http.Header, agentToken string)
	dialDesktop  func(ctx context.Context, rawURL string, header http.Header) (net.Conn, error)
}

func newEdgeHTTPClient() *http.Client {
	return &http.Client{
		// Approve waits up to the 45s decision deadline. A shorter
		// client timeout would cut that call off.
		Timeout: 45 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func newStreamHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func newLongHTTPClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (c *castletClient) edgeClient() *http.Client {
	if c.edge != nil {
		return c.edge
	}
	return newEdgeHTTPClient()
}

func (c *castletClient) streamClient() *http.Client {
	if c.stream != nil {
		return c.stream
	}
	return newStreamHTTPClient()
}

func (c *castletClient) longClient() *http.Client {
	if c.long != nil {
		return c.long
	}
	return newLongHTTPClient()
}

func (c *castletClient) checkEdge(endpoint, agentToken string) error {
	if strings.TrimSpace(agentToken) == "" {
		return errors.New("agent token is empty")
	}
	if c.validateEdge != nil {
		return c.validateEdge(endpoint)
	}
	u, err := url.Parse(endpoint)
	if err != nil || !edgeAllowed(u, false) {
		return errors.New("machine endpoint is invalid")
	}
	return nil
}

func (c *castletClient) applyAuth(h http.Header, agentToken string) {
	if c.edgeHeaders != nil {
		c.edgeHeaders(h, agentToken)
		return
	}
	h.Set("X-Cast-Authorization", "Bearer "+agentToken)
}

// Probe polls /castlet/health until the guest is ready or the deadline expires.
func (c *castletClient) Probe(ctx context.Context, endpoint, agentToken string) error {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return err
	}
	deadline := time.NewTimer(2 * time.Minute)
	defer deadline.Stop()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	var last string
	for {
		code, err := c.edgeOnce(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/health", agentToken, nil)
		if err == nil && code == http.StatusOK {
			return nil
		}
		if err != nil {
			last = "edge"
		} else if probeRetry(code) {
			last = fmt.Sprintf("status %d", code)
		} else {
			return fmt.Errorf("probe status %d", code)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("probe %s", last)
		case <-tick.C:
		}
	}
}

// probeRetry reports an edge status that can arrive before the guest is ready.
// 404, 429, 500, 502, 503, 504, and Cloudflare 520-530 are transient edge or
// origin startup states while the route or guest comes up. 403 is Cloudflare
// in front of a new machine address (error 1010). A status that lasts until
// the deadline still fails the probe. Any other status (such as 401) fails on
// the first response so callers can decide whether to retry auth.
func probeRetry(code int) bool {
	if code >= 520 && code <= 530 {
		return true
	}
	switch code {
	case http.StatusForbidden,
		http.StatusNotFound,
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// Stream opens message/send against the guest endpoint.
func (c *castletClient) Stream(ctx context.Context, endpoint, agentToken string, req runtime.Send) (runtime.Stream, error) {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return nil, err
	}
	rt := runtime.NewHTTP(endpoint)
	rt.SetToken(agentToken)
	h := http.Header{}
	c.applyAuth(h, agentToken)
	if auth := h.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		rt.SetEdgeToken(strings.TrimPrefix(auth, "Bearer "))
	}
	return rt.Open(ctx, req)
}

// Approve posts permission/respond to the guest.
func (c *castletClient) Approve(ctx context.Context, endpoint, agentToken, requestID string, allow bool) error {
	if strings.TrimSpace(requestID) == "" {
		return errors.New("missing request id")
	}
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      requestID,
		"method":  "permission/respond",
		"params": map[string]any{
			"id":       requestID,
			"approved": allow,
		},
	})
	if err != nil {
		return err
	}
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return err
	}
	code, raw, err := c.Call(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/", agentToken, payload)
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusNoContent && code != http.StatusAccepted {
		return fmt.Errorf("approve status %d", code)
	}
	if err := runtime.PermissionError(raw); err != nil {
		if errors.Is(err, runtime.ErrNoRequest) {
			return ErrNoRequest
		}
		return err
	}
	return nil
}

// Cancel posts task/cancel for one run id. A missing method, a refused
// call, or a transport failure returns ErrCancel and leaves the machine up.
func (c *castletClient) Cancel(ctx context.Context, endpoint, agentToken, streamID string) error {
	streamID = strings.TrimSpace(streamID)
	if streamID == "" || c.checkEdge(endpoint, agentToken) != nil {
		return ErrCancel
	}
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      streamID,
		"method":  "task/cancel",
		"params":  map[string]any{"id": streamID},
	})
	if err != nil {
		return ErrCancel
	}
	code, raw, err := c.Call(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/", agentToken, payload)
	if err != nil || (code != http.StatusOK && code != http.StatusNoContent && code != http.StatusAccepted) {
		return ErrCancel
	}
	if !runtime.CancelAccepted(raw) {
		return ErrCancel
	}
	return nil
}

// PutFile writes one workspace file to the guest.
func (c *castletClient) PutFile(ctx context.Context, endpoint, agentToken, name string, body io.Reader) error {
	rel, err := cleanName(name)
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(body, (32<<20)+1))
	if err != nil {
		return err
	}
	if len(raw) > 32<<20 {
		return errors.New("file is too large")
	}
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return err
	}
	code, err := c.edgeOnce(ctx, http.MethodPut, strings.TrimRight(endpoint, "/")+"/castlet/files/"+rel, agentToken, raw)
	if err != nil {
		return err
	}
	if code != http.StatusNoContent && code != http.StatusOK {
		return fmt.Errorf("put file status %d", code)
	}
	return nil
}

// GetFile reads one workspace file from the guest.
func (c *castletClient) GetFile(ctx context.Context, endpoint, agentToken, name string) (io.ReadCloser, error) {
	rel, err := cleanName(name)
	if err != nil {
		return nil, err
	}
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/files/"+rel, nil)
	if err != nil {
		return nil, err
	}
	c.applyAuth(req.Header, agentToken)
	res, err := c.edgeClient().Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("get file status %d", res.StatusCode)
	}
	return res.Body, nil
}

// Reload posts /castlet/reload and retries a 409 until the budget ends
// or the context is cancelled. The budget defaults to 30 seconds.
func (c *castletClient) Reload(ctx context.Context, endpoint, agentToken string) error {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return err
	}
	target := strings.TrimRight(endpoint, "/") + "/castlet/reload"
	budget := c.retryFor
	if budget <= 0 {
		budget = 30 * time.Second
	}
	wait := c.interval
	if wait <= 0 {
		wait = time.Second
	}
	deadline := time.Now().Add(budget)
	var last error
	for {
		code, err := c.edgeOnce(ctx, http.MethodPost, target, agentToken, nil)
		if err != nil {
			return err
		}
		if code == http.StatusOK || code == http.StatusNoContent {
			return nil
		}
		if code != http.StatusConflict {
			return fmt.Errorf("reload status %d", code)
		}
		last = errors.New("reload in progress")
		if time.Until(deadline) <= wait {
			return last
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		if wait < 8*time.Second {
			wait *= 2
		}
	}
}

// PushCLI posts the CLI token hash set to a running guest.
func (c *castletClient) PushCLI(ctx context.Context, endpoint, agentToken string, body []byte) error {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return err
	}
	code, err := c.edgeOnce(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/castlet/cli-tokens", agentToken, body)
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusNoContent {
		return fmt.Errorf("cli token push status %d", code)
	}
	return nil
}

// PullJournal reads journal entries after a sequence number.
func (c *castletClient) PullJournal(ctx context.Context, endpoint, agentToken string, after int) ([]byte, error) {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return nil, err
	}
	target := strings.TrimRight(endpoint, "/") + "/castlet/journal?after=" + strconv.Itoa(after)
	return c.edgeRead(ctx, http.MethodGet, target, agentToken, nil)
}

type healthBody struct {
	Ready   bool   `json:"ready"`
	Version string `json:"version"`
	Error   string `json:"error"`
}

type workspaceList struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// Health reads /castlet/health with the caller's deadline.
// 503 with an empty error is still booting. A non-empty error is a hard failure.
func (c *castletClient) Health(ctx context.Context, endpoint, agentToken string) (string, error) {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/health", nil)
	if err != nil {
		return "", err
	}
	c.applyAuth(req.Header, agentToken)
	resp, err := c.streamClient().Do(req)
	if err != nil {
		return "", ErrGuestWait
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed healthBody
	_ = json.Unmarshal(raw, &parsed)
	if resp.StatusCode == http.StatusOK && parsed.Ready {
		return parsed.Version, nil
	}
	if parsed.Error != "" {
		return "", ErrGuest
	}
	return "", ErrGuestWait
}

// ExportMemory streams GET /castlet/memory. The caller closes the body.
func (c *castletClient) ExportMemory(ctx context.Context, endpoint, agentToken string) (io.ReadCloser, error) {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return nil, err
	}
	return c.streamOpen(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/memory", agentToken, nil)
}

// ImportMemory streams PUT /castlet/memory. The caller's context is the deadline.
func (c *castletClient) ImportMemory(ctx context.Context, endpoint, agentToken string, body io.Reader) error {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return err
	}
	_, err := c.streamSend(ctx, http.MethodPut, strings.TrimRight(endpoint, "/")+"/castlet/memory", agentToken, body)
	return err
}

// Logs reads GET /castlet/logs.
// Callers must not use it on a paused machine. A guest request wakes one.
func (c *castletClient) Logs(ctx context.Context, endpoint, agentToken string) (string, error) {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return "", err
	}
	body, code, err := c.streamRead(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/logs", agentToken, nil)
	if err != nil || code != http.StatusOK {
		return "", ErrGuest
	}
	return string(body), nil
}

// ListWorkspace reads GET /castlet/files.
func (c *castletClient) ListWorkspace(ctx context.Context, endpoint, agentToken string) ([]WorkspaceFile, error) {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return nil, err
	}
	rc, err := c.streamOpen(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/files", agentToken, nil)
	if err != nil {
		return nil, ErrGuest
	}
	defer rc.Close()
	return parseWorkspaceList(rc, maxWorkspaceList)
}

func parseWorkspaceList(r io.Reader, limit int64) ([]WorkspaceFile, error) {
	if limit < 0 {
		return nil, ErrGuest
	}
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, ErrGuest
	}
	var listed []workspaceList
	if json.Unmarshal(raw, &listed) != nil {
		return nil, ErrGuest
	}
	out := make([]WorkspaceFile, 0, len(listed))
	for _, item := range listed {
		name := strings.TrimSpace(item.Name)
		if !safeWorkspace(name) {
			continue
		}
		out = append(out, WorkspaceFile{Name: name, Size: item.Size})
	}
	return out, nil
}

// ReadWorkspace streams GET /castlet/files/<name>.
func (c *castletClient) ReadWorkspace(ctx context.Context, endpoint, agentToken, name string) (io.ReadCloser, error) {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return nil, err
	}
	path, ok := workspacePath(name)
	if !ok {
		return nil, ErrGuest
	}
	return c.streamOpen(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/files/"+path, agentToken, nil)
}

// WriteWorkspace streams PUT /castlet/files/<name>.
func (c *castletClient) WriteWorkspace(ctx context.Context, endpoint, agentToken, name string, body io.Reader) error {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return err
	}
	path, ok := workspacePath(name)
	if !ok {
		return ErrGuest
	}
	_, err := c.streamSend(ctx, http.MethodPut, strings.TrimRight(endpoint, "/")+"/castlet/files/"+path, agentToken, body)
	return err
}

// ListMemoryFiles reads GET /castlet/memory/files.
// Older guest images without this route return ErrNoMemoryFiles.
func (c *castletClient) ListMemoryFiles(ctx context.Context, endpoint, agentToken string) ([]WorkspaceFile, error) {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/memory/files", nil)
	if err != nil {
		return nil, err
	}
	c.applyAuth(req.Header, agentToken)
	resp, err := c.streamClient().Do(req)
	if err != nil {
		return nil, ErrGuest
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNoMemoryFiles
	}
	if resp.StatusCode != http.StatusOK {
		return nil, ErrGuest
	}
	return parseWorkspaceList(resp.Body, maxWorkspaceList)
}

// ReadMemoryFile streams GET /castlet/memory/files/<name>.
func (c *castletClient) ReadMemoryFile(ctx context.Context, endpoint, agentToken, name string) (io.ReadCloser, error) {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return nil, err
	}
	path, ok := workspacePath(name)
	if !ok {
		return nil, ErrGuest
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/memory/files/"+path, nil)
	if err != nil {
		return nil, err
	}
	c.applyAuth(req.Header, agentToken)
	resp, err := c.streamClient().Do(req)
	if err != nil {
		return nil, ErrGuest
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, ErrGuest
	}
	return resp.Body, nil
}

// WriteMemoryFile streams PUT /castlet/memory/files/<name>.
func (c *castletClient) WriteMemoryFile(ctx context.Context, endpoint, agentToken, name string, body io.Reader) error {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return err
	}
	path, ok := workspacePath(name)
	if !ok {
		return ErrGuest
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, strings.TrimRight(endpoint, "/")+"/castlet/memory/files/"+path, body)
	if err != nil {
		return err
	}
	c.applyAuth(req.Header, agentToken)
	resp, err := c.streamClient().Do(req)
	if err != nil {
		return ErrGuest
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusNotFound {
		return ErrNoMemoryFiles
	}
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return ErrGuest
	}
	return nil
}

// DeleteMemoryFile calls DELETE /castlet/memory/files/<name>.
func (c *castletClient) DeleteMemoryFile(ctx context.Context, endpoint, agentToken, name string) error {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return err
	}
	path, ok := workspacePath(name)
	if !ok {
		return ErrGuest
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, strings.TrimRight(endpoint, "/")+"/castlet/memory/files/"+path, nil)
	if err != nil {
		return err
	}
	c.applyAuth(req.Header, agentToken)
	resp, err := c.streamClient().Do(req)
	if err != nil {
		return ErrGuest
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusNotFound {
		return ErrNoMemoryFiles
	}
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return ErrGuest
	}
	return nil
}

// ExportState streams GET /castlet/archive. The caller closes the body.
// A guest without the endpoint returns ErrNoArchive.
func (c *castletClient) ExportState(ctx context.Context, endpoint, agentToken string) (io.ReadCloser, error) {
	body, _, err := c.ExportArchive(ctx, endpoint, agentToken)
	return body, err
}

// ExportArchive streams GET /castlet/archive. partial is true when the guest
// can leave directory modes for a later piece. The caller closes the body.
func (c *castletClient) ExportArchive(ctx context.Context, endpoint, agentToken string) (io.ReadCloser, bool, error) {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return nil, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/archive", nil)
	if err != nil {
		return nil, false, err
	}
	c.applyAuth(req.Header, agentToken)
	resp, err := c.longClient().Do(req)
	if err != nil {
		return nil, false, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		resp.Body.Close()
		return nil, false, ErrGuest
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, false, ErrNoArchive
	}
	if resp.StatusCode == http.StatusConflict {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		return nil, false, &Unreadable{Path: unreadablePath(raw)}
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, false, ErrGuest
	}
	partial := resp.Header.Get(archivePartialHeader) == "1"
	return resp.Body, partial, nil
}

func unreadablePath(body []byte) string {
	line := strings.TrimSpace(string(body))
	const prefix = "unreadable "
	if !strings.HasPrefix(line, prefix) {
		return ""
	}
	path := strings.TrimSpace(strings.TrimPrefix(line, prefix))
	if strings.ContainsAny(path, "\r\n") || len(path) > 180 {
		return ""
	}
	return path
}

// ImportState streams one final PUT /castlet/archive. limit is the destination disk.
func (c *castletClient) ImportState(ctx context.Context, endpoint, agentToken string, body io.Reader, limit int64) (StateReceipt, error) {
	return c.PutArchive(ctx, endpoint, agentToken, body, limit, true)
}

// PutArchive streams one PUT /castlet/archive. final is false while a later
// piece may add files inside directories from this piece.
func (c *castletClient) PutArchive(ctx context.Context, endpoint, agentToken string, body io.Reader, limit int64, final bool) (StateReceipt, error) {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return StateReceipt{}, err
	}
	if limit <= 0 {
		limit = DefaultDisk
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, strings.TrimRight(endpoint, "/")+"/castlet/archive", body)
	if err != nil {
		return StateReceipt{}, err
	}
	c.applyAuth(req.Header, agentToken)
	req.Header.Set(archiveLimitHeader, strconv.FormatInt(limit, 10))
	if !final {
		req.Header.Set(archiveFinalHeader, "0")
	}
	resp, err := c.longClient().Do(req)
	if err != nil {
		return StateReceipt{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return StateReceipt{}, ErrGuest
	}
	if resp.StatusCode == http.StatusNotFound {
		return StateReceipt{}, ErrNoArchive
	}
	if resp.StatusCode == http.StatusRequestEntityTooLarge {
		return StateReceipt{}, ErrArchiveTooBig
	}
	if resp.StatusCode != http.StatusOK {
		return StateReceipt{}, ErrGuest
	}
	var parsed struct {
		SHA256 string `json:"sha256"`
		Files  int    `json:"files"`
		Memory int64  `json:"memory"`
		Bytes  int64  `json:"bytes"`
	}
	if json.Unmarshal(raw, &parsed) != nil || len(parsed.SHA256) != sha256.Size*2 {
		return StateReceipt{}, ErrGuest
	}
	decoded, err := hex.DecodeString(parsed.SHA256)
	if err != nil || len(decoded) != sha256.Size {
		return StateReceipt{}, ErrGuest
	}
	var sum [32]byte
	copy(sum[:], decoded)
	return StateReceipt{Sum: sum, Files: parsed.Files, Memory: parsed.Memory, Bytes: parsed.Bytes}, nil
}

// DialDesktop opens the computer socket on a running guest.
// A bad address or a guest that has no computer returns ErrGuest.
// The token is sent as a header and is not included in the error.
func (c *castletClient) DialDesktop(ctx context.Context, endpoint, agentToken string) (net.Conn, error) {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return nil, ErrGuest
	}
	if strings.ContainsAny(agentToken, "\r\n") {
		return nil, ErrGuest
	}
	header := http.Header{}
	c.applyAuth(header, agentToken)
	for name, vals := range header {
		if strings.ContainsAny(name, "\r\n") {
			return nil, ErrGuest
		}
		for _, v := range vals {
			if strings.ContainsAny(v, "\r\n") {
				return nil, ErrGuest
			}
		}
	}
	u := strings.TrimRight(endpoint, "/") + "/castlet/desktop"
	dial := c.dialDesktop
	if dial == nil {
		dial = desksock.Dial
	}
	conn, err := dial(ctx, u, header)
	if err != nil {
		return nil, ErrGuest
	}
	return conn, nil
}

// HoldDesktop tells the guest whether the person has the pointer.
func (c *castletClient) HoldDesktop(ctx context.Context, endpoint, agentToken string, held bool) error {
	if err := c.checkEdge(endpoint, agentToken); err != nil {
		return ErrGuest
	}
	body := `{"held":false}`
	if held {
		body = `{"held":true}`
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/castlet/desktop/held", strings.NewReader(body))
	if err != nil {
		return ErrGuest
	}
	c.applyAuth(req.Header, agentToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.edgeClient().Do(req)
	if err != nil {
		return ErrGuest
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	if resp.StatusCode != http.StatusOK {
		return ErrGuest
	}
	return nil
}

// Call executes one authenticated guest HTTP request without logging tokens or body.
func (c *castletClient) Call(ctx context.Context, method, target, agentToken string, body []byte) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rdr)
	if err != nil {
		return 0, nil, err
	}
	c.applyAuth(req.Header, agentToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.edgeClient().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, raw, err
}

func (c *castletClient) edgeOnce(ctx context.Context, method, target, agentToken string, body []byte) (int, error) {
	code, _, err := c.Call(ctx, method, target, agentToken, body)
	return code, err
}

func (c *castletClient) edgeRead(ctx context.Context, method, target, agentToken string, body []byte) ([]byte, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rdr)
	if err != nil {
		return nil, err
	}
	c.applyAuth(req.Header, agentToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.edgeClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("journal status %d", res.StatusCode)
	}
	return raw, nil
}

func (c *castletClient) streamOpen(ctx context.Context, method, target, agentToken string, body io.Reader) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	c.applyAuth(req.Header, agentToken)
	resp, err := c.streamClient().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		resp.Body.Close()
		return nil, ErrGuest
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, ErrGuest
	}
	return resp.Body, nil
}

func (c *castletClient) streamSend(ctx context.Context, method, target, agentToken string, body io.Reader) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return 0, err
	}
	c.applyAuth(req.Header, agentToken)
	resp, err := c.streamClient().Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return resp.StatusCode, ErrGuest
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return resp.StatusCode, ErrGuest
	}
	return resp.StatusCode, nil
}

func (c *castletClient) streamRead(ctx context.Context, method, target, agentToken string, body io.Reader) ([]byte, int, error) {
	rc, err := c.streamOpen(ctx, method, target, agentToken, body)
	if err != nil {
		if errors.Is(err, ErrGuest) {
			return nil, http.StatusBadGateway, err
		}
		return nil, 0, err
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, 1<<20))
	if err != nil {
		return nil, 0, err
	}
	return raw, http.StatusOK, nil
}

func safeWorkspace(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, `\`) || strings.ContainsRune(name, 0) {
		return false
	}
	low := strings.ToLower(name)
	if strings.Contains(low, "%2f") || strings.Contains(low, "%5c") || strings.Contains(low, "%00") || strings.Contains(low, "%2e%2e") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func workspacePath(name string) (string, bool) {
	if !safeWorkspace(name) {
		return "", false
	}
	parts := strings.Split(name, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/"), true
}

func cleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.Contains(name, "\\") {
		return "", errors.New("file name is invalid")
	}
	name = strings.Trim(name, "/")
	if name == "" || strings.Contains(name, "//") {
		return "", errors.New("file name is invalid")
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." {
			return "", errors.New("file name is invalid")
		}
	}
	return name, nil
}
