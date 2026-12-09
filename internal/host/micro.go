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
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/scott/castbot/internal/runtime"
)

const apiRoot = "https://api.digitalocean.com"

// Options configures the machine API client.
// Token is a writable machine token. Tests pass a stand-in and a BaseURL.
type Options struct {
	Token    string
	BaseURL  string
	HTTP     *http.Client
	Interval time.Duration
	RetryFor time.Duration
	// AddressFor is how long Create keeps polling after the API says running
	// while the hostname is still empty. Zero waits 60 seconds.
	AddressFor   time.Duration
	InsecureEdge bool
}

// MicroVM is the AgentHost that provisions one machine per agent.
type MicroVM struct {
	token      string
	base       string
	http       *http.Client
	edge       *http.Client
	interval   time.Duration
	retryFor   time.Duration
	addressFor time.Duration
	insecure   bool

	mu    sync.Mutex
	cache map[string]statusHit
}

type statusHit struct {
	at time.Time
	vm Machine
}

// New returns a client. It does not call the API.
func New(opt Options) (*MicroVM, error) {
	if strings.TrimSpace(opt.Token) == "" {
		return nil, errors.New("machine token is empty")
	}
	base := strings.TrimRight(opt.BaseURL, "/")
	if base == "" {
		base = apiRoot
	}
	client := opt.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	interval := opt.Interval
	if interval <= 0 {
		interval = time.Second
	}
	retryFor := opt.RetryFor
	if retryFor <= 0 {
		retryFor = 30 * time.Second
	}
	addressFor := opt.AddressFor
	if addressFor <= 0 {
		addressFor = 60 * time.Second
	}
	return &MicroVM{
		token:      opt.Token,
		base:       base,
		http:       client,
		interval:   interval,
		retryFor:   retryFor,
		addressFor: addressFor,
		insecure:   opt.InsecureEdge,
		edge: &http.Client{
			// Approve waits up to the 45s decision deadline. A shorter
			// client timeout would cut that call off.
			Timeout: 45 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// Create posts a machine, polls until it is running or failed, and deletes
// a failed machine. The caller can retry. A cancelled poll deletes the
// machine it already created so it is not left running.
func (m *MicroVM) Create(ctx context.Context, spec CreateSpec) (Machine, error) {
	if err := validateSpec(spec); err != nil {
		return Machine{}, err
	}
	vm, err := m.postCreate(ctx, spec)
	if err != nil {
		return Machine{}, err
	}
	if spec.Accepted != nil && vm.ID != "" {
		spec.Accepted(vm)
	}
	ready, err := m.poll(ctx, vm.ID)
	if err != nil {
		m.cleanup(vm.ID)
		return Machine{}, err
	}
	if ready.State == "failed" || ready.State == "terminated" {
		m.cleanup(ready.ID)
		return ready, &Failed{Reason: ready.Failure}
	}
	return ready, nil
}

// Status reads the machine API. It does not call the guest.
// A successful read is reused for a few seconds so a page load does not
// call the API again immediately. Pause, wake, and delete drop the cache.
func (m *MicroVM) Status(ctx context.Context, id string) (Machine, error) {
	if vm, ok := m.cached(id); ok {
		return vm, nil
	}
	vm, err := m.get(ctx, id)
	if err != nil {
		return Machine{}, err
	}
	m.remember(vm)
	return vm, nil
}

// Wake resumes a paused machine through the API.
func (m *MicroVM) Wake(ctx context.Context, id string) (Machine, error) {
	return m.action(ctx, id, "resume")
}

// Pause pauses a machine through the API.
func (m *MicroVM) Pause(ctx context.Context, id string) (Machine, error) {
	return m.action(ctx, id, "pause")
}

// Delete removes a machine. A 404 is success.
func (m *MicroVM) Delete(ctx context.Context, id string) error {
	if strings.TrimSpace(id) == "" || id == "pending" {
		return errors.New("missing machine id")
	}
	res, err := m.do(ctx, http.MethodDelete, "/v2/microvms/"+url.PathEscape(id), nil, "")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	m.forget(id)
	if res.StatusCode == http.StatusNoContent || res.StatusCode == http.StatusOK || res.StatusCode == http.StatusNotFound {
		io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		return nil
	}
	return m.apiErr(res, "")
}

// List returns the machines visible to the token. The live harness uses it
// to prove a machine this process created is gone.
func (m *MicroVM) List(ctx context.Context) ([]Machine, error) {
	res, err := m.do(ctx, http.MethodGet, "/v2/microvms?per_page=200", nil, "")
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, m.apiErr(res, "")
	}
	var body struct {
		MicroVMs []apiVM `json:"microvms"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&body); err != nil {
		return nil, err
	}
	out := make([]Machine, 0, len(body.MicroVMs))
	for _, vm := range body.MicroVMs {
		out = append(out, vm.machine(m.insecure))
	}
	return out, nil
}

// Probe calls the edge the way the platform probe did: the machine token
// in Authorization and the agent token in X-Cast-Authorization.
// It retries while the guest is still booting. Status never calls Probe.
func (m *MicroVM) Probe(ctx context.Context, endpoint, agentToken string) error {
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return err
	}
	deadline := time.NewTimer(2 * time.Minute)
	defer deadline.Stop()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	var last string
	for {
		code, err := m.edgeOnce(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/health", agentToken, nil)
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
// 502, 503, and 504 are the guest or the edge still coming up. 403 is
// Cloudflare in front of a new machine address (error 1010). A status that
// lasts until the deadline still fails the probe. Any other status fails
// on the first response.
func probeRetry(code int) bool {
	switch code {
	case http.StatusForbidden,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// Stream opens message/send through the edge. Both tokens are set.
// A paused machine resumes because the edge accepts the request.
func (m *MicroVM) Stream(ctx context.Context, endpoint, agentToken string, req runtime.Send) (runtime.Stream, error) {
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return nil, err
	}
	c := runtime.NewHTTP(endpoint)
	c.SetToken(agentToken)
	c.SetEdgeToken(m.token)
	return c.Open(ctx, req)
}

// Approve posts permission/respond through the edge.
func (m *MicroVM) Approve(ctx context.Context, endpoint, agentToken, requestID string, allow bool) error {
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
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return err
	}
	code, raw, err := m.EdgeCall(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/", agentToken, payload)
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
func (m *MicroVM) Cancel(ctx context.Context, endpoint, agentToken, streamID string) error {
	streamID = strings.TrimSpace(streamID)
	if streamID == "" || m.checkEdge(endpoint, agentToken) != nil {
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
	code, raw, err := m.EdgeCall(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/", agentToken, payload)
	if err != nil || (code != http.StatusOK && code != http.StatusNoContent && code != http.StatusAccepted) {
		return ErrCancel
	}
	if !runtime.CancelAccepted(raw) {
		return ErrCancel
	}
	return nil
}

// PutFile writes one workspace file through the edge.
func (m *MicroVM) PutFile(ctx context.Context, endpoint, agentToken, name string, body io.Reader) error {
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
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return err
	}
	code, err := m.edgeOnce(ctx, http.MethodPut, strings.TrimRight(endpoint, "/")+"/castlet/files/"+rel, agentToken, raw)
	if err != nil {
		return err
	}
	if code != http.StatusNoContent && code != http.StatusOK {
		return fmt.Errorf("put file status %d", code)
	}
	return nil
}

// GetFile reads one workspace file through the edge.
func (m *MicroVM) GetFile(ctx context.Context, endpoint, agentToken, name string) (io.ReadCloser, error) {
	rel, err := cleanName(name)
	if err != nil {
		return nil, err
	}
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/files/"+rel, nil)
	if err != nil {
		return nil, err
	}
	m.edgeAuth(req, agentToken)
	res, err := m.edge.Do(req)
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
// or the context is cancelled. The budget is about 30 seconds.
func (m *MicroVM) Reload(ctx context.Context, endpoint, agentToken string) error {
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return err
	}
	target := strings.TrimRight(endpoint, "/") + "/castlet/reload"
	budget := m.retryFor
	if budget <= 0 {
		budget = 30 * time.Second
	}
	wait := m.interval
	if wait <= 0 {
		wait = time.Second
	}
	deadline := time.Now().Add(budget)
	var last error
	for {
		code, err := m.edgeOnce(ctx, http.MethodPost, target, agentToken, nil)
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

func (m *MicroVM) poll(ctx context.Context, id string) (Machine, error) {
	tick := time.NewTicker(m.interval)
	defer tick.Stop()
	var waiting time.Time
	budget := m.addressFor
	if budget <= 0 {
		budget = 60 * time.Second
	}
	for {
		vm, err := m.get(ctx, id)
		if err != nil {
			return Machine{}, err
		}
		switch vm.State {
		case "failed", "terminated", "paused":
			return vm, nil
		case "running":
			// A running machine can still have an empty hostname. The API
			// publishes it only once the URL is ACTIVE. Keep polling until
			// it appears. A published hostname that fails the edge check is
			// rejected immediately and is not treated like a missing one.
			if vm.Endpoint != "" || vm.AddressRejected {
				return vm, nil
			}
			if waiting.IsZero() {
				waiting = time.Now()
			}
			if time.Since(waiting) >= budget {
				return vm, nil
			}
		}
		select {
		case <-ctx.Done():
			return Machine{}, ctx.Err()
		case <-tick.C:
		}
	}
}

func (m *MicroVM) cleanup(id string) {
	cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = m.Delete(cctx, id)
}

func (m *MicroVM) postCreate(ctx context.Context, spec CreateSpec) (Machine, error) {
	idle := spec.Idle
	if idle <= 0 {
		idle = DefaultIdle
	}
	body, err := json.Marshal(createReq{
		Name:     spec.Name,
		Region:   spec.Region,
		Size:     sizeReq{CPU: spec.CPU, Memory: spec.MemoryMiB},
		Source:   sourceReq{OCIRef: spec.Image},
		HTTPPort: spec.HTTPPort,
		AutoPause: autoReq{
			Idle: formatIdle(idle),
		},
		Tags: machineTags(spec),
		Env: map[string]string{
			"CASTBOT_URL":             spec.ControlURL,
			"CASTBOT_AGENT_ID":        spec.AgentID,
			"CASTBOT_BOOTSTRAP_TOKEN": spec.Bootstrap,
		},
	})
	if err != nil {
		return Machine{}, err
	}
	res, err := m.do(ctx, http.MethodPost, "/v2/microvms", body, spec.Bootstrap)
	if err != nil {
		return Machine{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusOK && res.StatusCode != http.StatusAccepted {
		return Machine{}, m.apiErr(res, spec.Bootstrap)
	}
	vm, err := decodeVM(res.Body)
	if err != nil {
		return Machine{}, err
	}
	out := vm.machine(m.insecure)
	if out.ID == "" {
		return Machine{}, errors.New("machine id missing")
	}
	return out, nil
}

func (m *MicroVM) get(ctx context.Context, id string) (Machine, error) {
	if strings.TrimSpace(id) == "" || id == "pending" {
		return Machine{}, errors.New("missing machine id")
	}
	res, err := m.do(ctx, http.MethodGet, "/v2/microvms/"+url.PathEscape(id), nil, "")
	if err != nil {
		return Machine{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return Machine{}, m.apiErr(res, "")
	}
	vm, err := decodeVM(res.Body)
	if err != nil {
		return Machine{}, err
	}
	return vm.machine(m.insecure), nil
}

func (m *MicroVM) action(ctx context.Context, id, name string) (Machine, error) {
	if strings.TrimSpace(id) == "" || id == "pending" {
		return Machine{}, errors.New("missing machine id")
	}
	m.forget(id)
	res, err := m.do(ctx, http.MethodPost, "/v2/microvms/"+url.PathEscape(id)+"/"+name, nil, "")
	if err != nil {
		return Machine{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusAccepted {
		return Machine{}, m.apiErr(res, "")
	}
	vm, err := decodeVM(res.Body)
	if err != nil {
		return Machine{}, err
	}
	out := vm.machine(m.insecure)
	m.remember(out)
	return out, nil
}

func (m *MicroVM) do(ctx context.Context, method, path string, body []byte, secret string) (*http.Response, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, m.base+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+m.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := m.http.Do(req)
	if err != nil {
		return nil, errors.New(redact(err.Error(), secret, m.token))
	}
	return res, nil
}

func (m *MicroVM) apiErr(res *http.Response, secret string) error {
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	msg := strings.TrimSpace(string(raw))
	if len(msg) > 300 {
		msg = msg[:300]
	}
	msg = redact(msg, secret, m.token)
	msg = strings.Join(strings.Fields(msg), " ")
	if msg == "" {
		return fmt.Errorf("machine api status %d", res.StatusCode)
	}
	return fmt.Errorf("machine api status %d: %s", res.StatusCode, msg)
}

// WaitGone polls until the machine API returns 404.
// terminating is still in progress. The caller bounds the wait with ctx.
func (m *MicroVM) WaitGone(ctx context.Context, id string) error {
	wait := m.interval
	if wait <= 0 {
		wait = time.Second
	}
	var state string
	for {
		m.forget(id)
		got, err := m.Status(ctx, id)
		if err != nil {
			if strings.Contains(err.Error(), "status 404") {
				return nil
			}
			return err
		}
		state = got.State
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("machine %s still %s", id, state)
		case <-timer.C:
		}
	}
}

// WaitUnlisted polls List until match returns false for every row.
// A terminating row is still in progress.
func (m *MicroVM) WaitUnlisted(ctx context.Context, match func(Machine) bool) error {
	wait := m.interval
	if wait <= 0 {
		wait = time.Second
	}
	var state string
	for {
		list, err := m.List(ctx)
		if err != nil {
			return err
		}
		found := false
		for _, got := range list {
			if match != nil && match(got) {
				found = true
				state = got.State
			}
		}
		if !found {
			return nil
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("machine still listed %s", state)
		case <-timer.C:
		}
	}
}

// PushCLI posts the CLI token hash set to a running guest.
func (m *MicroVM) PushCLI(ctx context.Context, endpoint, agentToken string, body []byte) error {
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return err
	}
	code, err := m.edgeOnce(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/castlet/cli-tokens", agentToken, body)
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusNoContent {
		return fmt.Errorf("cli token push status %d", code)
	}
	return nil
}

// PullJournal reads journal entries after a sequence number.
func (m *MicroVM) PullJournal(ctx context.Context, endpoint, agentToken string, after int) ([]byte, error) {
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return nil, err
	}
	target := strings.TrimRight(endpoint, "/") + "/castlet/journal?after=" + strconv.Itoa(after)
	return m.edgeRead(ctx, http.MethodGet, target, agentToken, nil)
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
func (m *MicroVM) Health(ctx context.Context, endpoint, agentToken string) (string, error) {
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/health", nil)
	if err != nil {
		return "", err
	}
	m.edgeAuth(req, agentToken)
	resp, err := m.streamClient().Do(req)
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
func (m *MicroVM) ExportMemory(ctx context.Context, endpoint, agentToken string) (io.ReadCloser, error) {
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return nil, err
	}
	return m.streamOpen(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/memory", agentToken, nil)
}

// ImportMemory streams PUT /castlet/memory. The caller's context is the deadline.
func (m *MicroVM) ImportMemory(ctx context.Context, endpoint, agentToken string, body io.Reader) error {
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return err
	}
	_, err := m.streamSend(ctx, http.MethodPut, strings.TrimRight(endpoint, "/")+"/castlet/memory", agentToken, body)
	return err
}

// Logs reads GET /castlet/logs.
// Callers must not use it on a paused machine. A guest request wakes one.
func (m *MicroVM) Logs(ctx context.Context, endpoint, agentToken string) (string, error) {
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return "", err
	}
	body, code, err := m.streamRead(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/logs", agentToken, nil)
	if err != nil || code != http.StatusOK {
		return "", ErrGuest
	}
	return string(body), nil
}

// maxWorkspaceList bounds GET /castlet/files. A coding checkout can list
// tens of thousands of names. Reading only 1 MiB cut the JSON, so the
// copy stopped before any file moved.
const maxWorkspaceList = 64 << 20

// ListWorkspace reads GET /castlet/files.
func (m *MicroVM) ListWorkspace(ctx context.Context, endpoint, agentToken string) ([]WorkspaceFile, error) {
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return nil, err
	}
	rc, err := m.streamOpen(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/files", agentToken, nil)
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
func (m *MicroVM) ReadWorkspace(ctx context.Context, endpoint, agentToken, name string) (io.ReadCloser, error) {
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return nil, err
	}
	path, ok := workspacePath(name)
	if !ok {
		return nil, ErrGuest
	}
	return m.streamOpen(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/files/"+path, agentToken, nil)
}

// ExportState streams GET /castlet/archive. The caller closes the body.
// A guest without the endpoint returns ErrNoArchive.
func (m *MicroVM) ExportState(ctx context.Context, endpoint, agentToken string) (io.ReadCloser, error) {
	body, _, err := m.ExportArchive(ctx, endpoint, agentToken)
	return body, err
}

// ExportArchive streams GET /castlet/archive. partial is true when the guest
// can leave directory modes for a later piece. The caller closes the body.
func (m *MicroVM) ExportArchive(ctx context.Context, endpoint, agentToken string) (io.ReadCloser, bool, error) {
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return nil, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/castlet/archive", nil)
	if err != nil {
		return nil, false, err
	}
	m.edgeAuth(req, agentToken)
	resp, err := m.longClient().Do(req)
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

// shareReadArgv adds group read on the trees a replace copies.
// chmod does not follow a symlink. The arguments are fixed.
var shareReadArgv = []string{"sh", "-c", "chmod -R g+rX /app/agent/memory /app/agent/workspace /app/.local"}

// ShareGuestRead runs that chmod on one machine. An old guest can then read
// an agent-owned file. A refused command does not change the guest.
func (m *MicroVM) ShareGuestRead(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" || id == "pending" || strings.Contains(id, "/") {
		return errors.New("share read")
	}
	body, err := json.Marshal(map[string]any{"argv": shareReadArgv})
	if err != nil {
		return errors.New("share read")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.base+"/v2/microvms/"+url.PathEscape(id)+"/exec", bytes.NewReader(body))
	if err != nil {
		return errors.New("share read")
	}
	req.Header.Set("Authorization", "Bearer "+m.token)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 50 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return errors.New("share read")
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return errors.New("share read")
	}
	return nil
}

// ImportState streams one final PUT /castlet/archive. limit is the destination disk.
func (m *MicroVM) ImportState(ctx context.Context, endpoint, agentToken string, body io.Reader, limit int64) (StateReceipt, error) {
	return m.PutArchive(ctx, endpoint, agentToken, body, limit, true)
}

// PutArchive streams one PUT /castlet/archive. final is false while a later
// piece may add files inside directories from this piece.
func (m *MicroVM) PutArchive(ctx context.Context, endpoint, agentToken string, body io.Reader, limit int64, final bool) (StateReceipt, error) {
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return StateReceipt{}, err
	}
	if limit <= 0 {
		limit = DefaultDisk
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, strings.TrimRight(endpoint, "/")+"/castlet/archive", body)
	if err != nil {
		return StateReceipt{}, err
	}
	m.edgeAuth(req, agentToken)
	req.Header.Set(archiveLimitHeader, strconv.FormatInt(limit, 10))
	if !final {
		req.Header.Set(archiveFinalHeader, "0")
	}
	resp, err := m.longClient().Do(req)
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

const archiveLimitHeader = "X-Castbot-Archive-Limit"
const archivePartialHeader = "X-Castbot-Archive-Partial"
const archiveFinalHeader = "X-Castbot-Archive-Final"

func (m *MicroVM) longClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// WriteWorkspace streams PUT /castlet/files/<name>.
func (m *MicroVM) WriteWorkspace(ctx context.Context, endpoint, agentToken, name string, body io.Reader) error {
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return err
	}
	path, ok := workspacePath(name)
	if !ok {
		return ErrGuest
	}
	_, err := m.streamSend(ctx, http.MethodPut, strings.TrimRight(endpoint, "/")+"/castlet/files/"+path, agentToken, body)
	return err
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

func (m *MicroVM) streamClient() *http.Client {
	return &http.Client{
		Timeout: 60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (m *MicroVM) streamOpen(ctx context.Context, method, target, agentToken string, body io.Reader) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	m.edgeAuth(req, agentToken)
	resp, err := m.streamClient().Do(req)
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

func (m *MicroVM) streamSend(ctx context.Context, method, target, agentToken string, body io.Reader) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return 0, err
	}
	m.edgeAuth(req, agentToken)
	resp, err := m.streamClient().Do(req)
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

func (m *MicroVM) streamRead(ctx context.Context, method, target, agentToken string, body io.Reader) ([]byte, int, error) {
	rc, err := m.streamOpen(ctx, method, target, agentToken, body)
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

func (m *MicroVM) edgeRead(ctx context.Context, method, target, agentToken string, body []byte) ([]byte, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rdr)
	if err != nil {
		return nil, err
	}
	m.edgeAuth(req, agentToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := m.edge.Do(req)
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

// EdgeCall is one authenticated guest request. Live tests use it for the
// clock and for a CLI token call. It does not log the token or the body.
func (m *MicroVM) EdgeCall(ctx context.Context, method, target, agentToken string, body []byte) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rdr)
	if err != nil {
		return 0, nil, err
	}
	m.edgeAuth(req, agentToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := m.edge.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, raw, err
}

func (m *MicroVM) edgeOnce(ctx context.Context, method, target, agentToken string, body []byte) (int, error) {
	code, _, err := m.EdgeCall(ctx, method, target, agentToken, body)
	return code, err
}

func (m *MicroVM) edgeAuth(req *http.Request, agentToken string) {
	req.Header.Set("Authorization", "Bearer "+m.token)
	req.Header.Set("X-Cast-Authorization", "Bearer "+agentToken)
}

func decodeVM(r io.Reader) (apiVM, error) {
	var body struct {
		MicroVM apiVM `json:"microvm"`
	}
	if err := json.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&body); err != nil {
		return apiVM{}, err
	}
	return body.MicroVM, nil
}

type createReq struct {
	Name      string            `json:"name"`
	Region    string            `json:"region"`
	Size      sizeReq           `json:"size"`
	Source    sourceReq         `json:"source"`
	HTTPPort  int               `json:"http_port"`
	AutoPause autoReq           `json:"auto_pause"`
	Tags      []string          `json:"tags"`
	Env       map[string]string `json:"environment"`
}

type sizeReq struct {
	CPU    int `json:"cpu"`
	Memory int `json:"memory"`
}

type sourceReq struct {
	OCIRef string `json:"oci_ref"`
}

type autoReq struct {
	Idle string `json:"idle_timeout"`
}

type apiVM struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	State   string   `json:"state"`
	Region  string   `json:"region"`
	Failure string   `json:"failure_reason"`
	Tags    []string `json:"tags"`
	Size    struct {
		CPU    int `json:"cpu"`
		Memory int `json:"memory"`
	} `json:"size"`
	Source struct {
		OCI string `json:"oci_ref"`
	} `json:"source"`
	URLs []apiURL `json:"urls"`
}

type apiURL struct {
	Default  bool   `json:"default"`
	Hostname string `json:"hostname"`
	Status   string `json:"status"`
}

func (v apiVM) machine(insecure bool) Machine {
	ep, rejected := classifyAddress(v.URLs, insecure)
	return Machine{
		ID:              v.ID,
		Name:            v.Name,
		State:           v.State,
		Failure:         v.Failure,
		Endpoint:        ep,
		AddressRejected: rejected,
		Image:           v.Source.OCI,
		Region:          v.Region,
		CPU:             v.Size.CPU,
		Memory:          v.Size.Memory,
		Tags:            append([]string(nil), v.Tags...),
	}
}

// classifyAddress separates a hostname that is not published yet from one
// that was published and then failed the edge check.
func classifyAddress(urls []apiURL, insecure bool) (endpoint string, rejected bool) {
	raw, status, ok := chooseURL(urls)
	if !ok || strings.EqualFold(status, "PENDING") || strings.TrimSpace(raw) == "" {
		return "", false
	}
	ep := endpointFromHost(raw, insecure)
	if ep == "" {
		return "", true
	}
	return ep, false
}

func chooseURL(urls []apiURL) (hostname, status string, ok bool) {
	var picked apiURL
	found := false
	for _, u := range urls {
		if !found || u.Default {
			picked = u
			found = true
		}
		if u.Default {
			break
		}
	}
	if !found {
		return "", "", false
	}
	return picked.Hostname, picked.Status, true
}

func endpoint(urls []apiURL, insecure bool) string {
	ep, _ := classifyAddress(urls, insecure)
	return ep
}

func endpointFromHost(raw string, insecure bool) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || !edgeAllowed(u, insecure) {
			return ""
		}
		return strings.TrimRight(raw, "/")
	}
	if insecure {
		return "http://" + raw
	}
	if !edgeSuffix(raw) {
		return ""
	}
	return "https://" + raw
}

func edgeSuffix(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	return host == "microvm.ondigitalocean.com" || strings.HasSuffix(host, ".microvm.ondigitalocean.com")
}

func edgeAllowed(u *url.URL, insecure bool) bool {
	if u == nil || u.Hostname() == "" {
		return false
	}
	if insecure {
		return u.Scheme == "http" || u.Scheme == "https"
	}
	return u.Scheme == "https" && edgeSuffix(u.Hostname())
}

func validateSpec(spec CreateSpec) error {
	if spec.Name == "" || spec.AgentID == "" || spec.Image == "" || spec.Bootstrap == "" {
		return errors.New("machine spec is incomplete")
	}
	if strings.ContainsAny(spec.Name, " /") || spec.Name != strings.ToLower(spec.Name) {
		return errors.New("machine name is invalid")
	}
	u, err := url.Parse(spec.ControlURL)
	if err != nil || u.Host == "" || !strings.EqualFold(u.Scheme, "https") {
		return errors.New("control plane URL must use https")
	}
	if spec.Region == "" {
		return errors.New("machine region is empty")
	}
	if !AllowedSize(spec.CPU, spec.MemoryMiB) {
		return errors.New("machine size must be 1:2048, 2:4096, or 8:16384")
	}
	if spec.HTTPPort != DefaultHTTPPort {
		return errors.New("machine http port must be 8080")
	}
	return nil
}

func formatIdle(d time.Duration) string {
	if d <= 0 {
		d = DefaultIdle
	}
	if d > 4*time.Hour {
		d = 4 * time.Hour
	}
	d = d.Truncate(time.Second)
	if d >= time.Hour && d%time.Hour == 0 {
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	return fmt.Sprintf("%ds", int(d/time.Second))
}

func redact(msg, secret, token string) string {
	if secret != "" {
		msg = strings.ReplaceAll(msg, secret, "[redacted]")
	}
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "[redacted]")
	}
	return msg
}

func (m *MicroVM) checkEdge(endpoint, agentToken string) error {
	if strings.TrimSpace(agentToken) == "" {
		return errors.New("agent token is empty")
	}
	u, err := url.Parse(endpoint)
	if err != nil || !edgeAllowed(u, m.insecure) {
		return errors.New("machine endpoint is invalid")
	}
	return nil
}

const (
	// statusReuse is how long Status itself skips the API.
	statusReuse = 5 * time.Second
	// statusWarm is how long a page may paint a saved Status without calling the API.
	statusWarm = 30 * time.Second
)

func (m *MicroVM) cached(id string) (Machine, bool) {
	return m.cachedFor(id, statusReuse)
}

// CachedStatus returns a Status result already in memory.
// A miss does not call the API and does not wake the guest.
func (m *MicroVM) CachedStatus(id string) (Machine, bool) {
	return m.cachedFor(id, statusWarm)
}

// ForgetStatus drops a saved Status so the next read calls the API.
// It does not wake the guest.
func (m *MicroVM) ForgetStatus(id string) {
	m.forget(id)
}

func (m *MicroVM) cachedFor(id string, max time.Duration) (Machine, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	hit, ok := m.cache[id]
	if !ok || time.Since(hit.at) >= max {
		return Machine{}, false
	}
	return hit.vm, true
}

func (m *MicroVM) remember(vm Machine) {
	if vm.ID == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cache == nil {
		m.cache = map[string]statusHit{}
	}
	m.cache[vm.ID] = statusHit{at: time.Now(), vm: vm}
}

func (m *MicroVM) forget(id string) {
	m.mu.Lock()
	delete(m.cache, id)
	m.mu.Unlock()
}

func machineTags(spec CreateSpec) []string {
	tags := []string{"castbot", "agent:" + spec.AgentID}
	seen := map[string]bool{"castbot": true, "agent:" + spec.AgentID: true}
	for _, tag := range spec.Tags {
		tag = strings.TrimSpace(tag)
		if tag == "" || seen[tag] || strings.ContainsAny(tag, " ,") {
			continue
		}
		seen[tag] = true
		tags = append(tags, tag)
	}
	return tags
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
