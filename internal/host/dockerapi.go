package host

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
	"os"
	"strconv"
	"strings"
	"time"
)

const defaultDockerSocket = "/var/run/docker.sock"

// ErrNotFound means the requested Docker resource does not exist.
var ErrNotFound = errors.New("docker resource not found")

type dockerAPIError struct {
	StatusCode int
	Message    string
}

func (e *dockerAPIError) Error() string {
	if e == nil {
		return "docker api error"
	}
	if e.Message == "" {
		return fmt.Sprintf("docker api status %d", e.StatusCode)
	}
	return fmt.Sprintf("docker api status %d: %s", e.StatusCode, e.Message)
}

func (e *dockerAPIError) Unwrap() error {
	if e != nil && e.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	return nil
}

// dockerClient is a minimal stdlib HTTP client for the Docker Engine API.
type dockerClient struct {
	base     string
	http     *http.Client
	pullHTTP *http.Client
}

func newDockerClient(rawHost string, custom *http.Client) (*dockerClient, error) {
	rawHost = strings.TrimSpace(rawHost)
	if rawHost == "" {
		rawHost = strings.TrimSpace(os.Getenv("DOCKER_HOST"))
	}
	if rawHost == "" {
		rawHost = defaultDockerSocket
	}

	switch {
	case strings.HasPrefix(rawHost, "unix://") || strings.HasPrefix(rawHost, "/"):
		sockPath := strings.TrimPrefix(rawHost, "unix://")
		if sockPath == "" {
			return nil, errors.New("docker socket path is empty")
		}
		client := custom
		pullClient := custom
		if client == nil {
			dialer := &net.Dialer{Timeout: 10 * time.Second}
			tr := &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return dialer.DialContext(ctx, "unix", sockPath)
				},
			}
			client = &http.Client{
				Timeout:   60 * time.Second,
				Transport: tr,
			}
			// Image pulls can take several minutes; rely on the caller context deadline.
			pullClient = &http.Client{Transport: tr}
		}
		return &dockerClient{base: "http://docker", http: client, pullHTTP: pullClient}, nil

	case strings.HasPrefix(rawHost, "tcp://"):
		rawHost = "http://" + strings.TrimPrefix(rawHost, "tcp://")
		fallthrough

	case strings.HasPrefix(rawHost, "http://"), strings.HasPrefix(rawHost, "https://"):
		u, err := url.Parse(rawHost)
		if err != nil || u.Host == "" {
			return nil, errors.New("docker host URL is invalid")
		}
		client := custom
		pullClient := custom
		if client == nil {
			tr := http.DefaultTransport.(*http.Transport).Clone()
			client = &http.Client{
				Timeout:   60 * time.Second,
				Transport: tr,
			}
			pullClient = &http.Client{Transport: tr}
		}
		return &dockerClient{base: strings.TrimRight(u.String(), "/"), http: client, pullHTTP: pullClient}, nil

	default:
		return nil, fmt.Errorf("unsupported docker host scheme")
	}
}

func (c *dockerClient) closeIdle() {
	if c == nil {
		return
	}
	if c.http != nil {
		c.http.CloseIdleConnections()
	}
	if c.pullHTTP != nil && c.pullHTTP != c.http {
		c.pullHTTP.CloseIdleConnections()
	}
}

func (c *dockerClient) do(ctx context.Context, method, path string, payload any, secrets ...string) (*http.Response, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, errors.New(redactAll(err.Error(), secrets...))
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, errors.New(redactAll(err.Error(), secrets...))
	}
	return res, nil
}

func (c *dockerClient) apiErr(res *http.Response, secrets ...string) error {
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	var parsed struct {
		Message string `json:"message"`
	}
	msg := ""
	if json.Unmarshal(raw, &parsed) == nil && strings.TrimSpace(parsed.Message) != "" {
		msg = parsed.Message
	} else {
		msg = strings.TrimSpace(string(raw))
	}
	if len(msg) > 300 {
		msg = msg[:300]
	}
	msg = redactAll(msg, secrets...)
	msg = strings.Join(strings.Fields(msg), " ")
	return &dockerAPIError{StatusCode: res.StatusCode, Message: msg}
}

func redactAll(msg string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			msg = strings.ReplaceAll(msg, secret, "[redacted]")
		}
	}
	return msg
}

type dockerSystemInfo struct {
	NCPU     int   `json:"NCPU"`
	MemTotal int64 `json:"MemTotal"`
}

func (c *dockerClient) systemInfo(ctx context.Context) (dockerSystemInfo, error) {
	res, err := c.do(ctx, http.MethodGet, "/info", nil)
	if err != nil {
		return dockerSystemInfo{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return dockerSystemInfo{}, c.apiErr(res)
	}
	var out dockerSystemInfo
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&out); err != nil {
		return dockerSystemInfo{}, err
	}
	return out, nil
}

type dockerNetwork struct {
	ID     string            `json:"Id"`
	Name   string            `json:"Name"`
	Driver string            `json:"Driver"`
	Labels map[string]string `json:"Labels"`
}

type dockerNetworkCreateRequest struct {
	Name           string            `json:"Name"`
	Driver         string            `json:"Driver"`
	CheckDuplicate bool              `json:"CheckDuplicate,omitempty"`
	Options        map[string]string `json:"Options,omitempty"`
	Labels         map[string]string `json:"Labels,omitempty"`
}

func (c *dockerClient) networkInspect(ctx context.Context, name string) (dockerNetwork, error) {
	res, err := c.do(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil)
	if err != nil {
		return dockerNetwork{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return dockerNetwork{}, c.apiErr(res)
	}
	var out dockerNetwork
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out); err != nil {
		return dockerNetwork{}, err
	}
	return out, nil
}

func (c *dockerClient) networkCreate(ctx context.Context, req dockerNetworkCreateRequest) error {
	res, err := c.do(ctx, http.MethodPost, "/networks/create", req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusOK {
		return c.apiErr(res)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	return nil
}

type dockerVolumeCreateRequest struct {
	Name   string            `json:"Name"`
	Labels map[string]string `json:"Labels,omitempty"`
}

func (c *dockerClient) volumeCreate(ctx context.Context, req dockerVolumeCreateRequest) error {
	res, err := c.do(ctx, http.MethodPost, "/volumes/create", req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusOK {
		return c.apiErr(res)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	return nil
}

func (c *dockerClient) volumeRemove(ctx context.Context, name string) error {
	res, err := c.do(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(name), nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNoContent || res.StatusCode == http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		return nil
	}
	return c.apiErr(res)
}

type dockerContainerCreateRequest struct {
	Image            string                  `json:"Image"`
	Env              []string                `json:"Env,omitempty"`
	Labels           map[string]string       `json:"Labels,omitempty"`
	ExposedPorts     map[string]struct{}     `json:"ExposedPorts,omitempty"`
	HostConfig       dockerHostConfig        `json:"HostConfig"`
	NetworkingConfig *dockerNetworkingConfig `json:"NetworkingConfig,omitempty"`
}

type dockerHostConfig struct {
	Binds        []string                       `json:"Binds,omitempty"`
	Mounts       []dockerMount                  `json:"Mounts,omitempty"`
	PortBindings map[string][]dockerPortBinding `json:"PortBindings,omitempty"`
	ExtraHosts   []string                       `json:"ExtraHosts,omitempty"`
	NetworkMode  string                         `json:"NetworkMode,omitempty"`
	SecurityOpt  []string                       `json:"SecurityOpt,omitempty"`
	CapDrop      []string                       `json:"CapDrop,omitempty"`
	CapAdd       []string                       `json:"CapAdd,omitempty"`
	NanoCpus     int64                          `json:"NanoCpus,omitempty"`
	Memory       int64                          `json:"Memory,omitempty"`
	MemorySwap   int64                          `json:"MemorySwap,omitempty"`
	PidsLimit    *int64                         `json:"PidsLimit,omitempty"`
	ShmSize      int64                          `json:"ShmSize,omitempty"`
}

type dockerMount struct {
	Type     string `json:"Type"`
	Source   string `json:"Source"`
	Target   string `json:"Target"`
	ReadOnly bool   `json:"ReadOnly,omitempty"`
}

type dockerPortBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

type dockerNetworkingConfig struct {
	EndpointsConfig map[string]dockerEndpointSettings `json:"EndpointsConfig,omitempty"`
}

type dockerEndpointSettings struct{}

func splitImageRef(ref string) (fromImage, tag string) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", ""
	}
	if strings.Contains(ref, "@") {
		return ref, ""
	}
	lastSlash := strings.LastIndex(ref, "/")
	lastColon := strings.LastIndex(ref, ":")
	if lastColon > lastSlash {
		return ref[:lastColon], ref[lastColon+1:]
	}
	return ref, "latest"
}

func (c *dockerClient) imagePull(ctx context.Context, image string) error {
	fromImage, tag := splitImageRef(image)
	if fromImage == "" {
		return errors.New("docker image is empty")
	}
	q := url.Values{}
	q.Set("fromImage", fromImage)
	if tag != "" {
		q.Set("tag", tag)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/images/create?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	client := c.pullHTTP
	if client == nil {
		client = c.http
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return c.apiErr(res)
	}
	dec := json.NewDecoder(io.LimitReader(res.Body, 64<<20))
	for {
		var ev struct {
			Error       string `json:"error"`
			ErrorDetail struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if err := dec.Decode(&ev); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("docker image pull stream: %w", err)
		}
		msg := strings.TrimSpace(ev.ErrorDetail.Message)
		if msg == "" {
			msg = strings.TrimSpace(ev.Error)
		}
		if msg != "" {
			if len(msg) > 300 {
				msg = msg[:300]
			}
			msg = strings.Join(strings.Fields(msg), " ")
			return fmt.Errorf("docker image pull failed: %s", msg)
		}
	}
}

func (c *dockerClient) containerCreate(ctx context.Context, name string, req dockerContainerCreateRequest, secrets ...string) (string, error) {
	path := "/containers/create"
	if name != "" {
		path += "?name=" + url.QueryEscape(name)
	}
	res, err := c.do(ctx, http.MethodPost, path, req, secrets...)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusOK {
		return "", c.apiErr(res, secrets...)
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out); err != nil {
		return "", err
	}
	if strings.TrimSpace(out.ID) == "" {
		return "", errors.New("docker container id missing")
	}
	return out.ID, nil
}

func (c *dockerClient) containerStart(ctx context.Context, id string) error {
	res, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/start", nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNoContent || res.StatusCode == http.StatusNotModified || res.StatusCode == http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		return nil
	}
	return c.apiErr(res)
}

func (c *dockerClient) containerStop(ctx context.Context, id string, timeoutSec int) error {
	path := "/containers/" + url.PathEscape(id) + "/stop"
	if timeoutSec > 0 {
		path += "?t=" + strconv.Itoa(timeoutSec)
	}
	res, err := c.do(ctx, http.MethodPost, path, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNoContent || res.StatusCode == http.StatusNotModified || res.StatusCode == http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		return nil
	}
	return c.apiErr(res)
}

func (c *dockerClient) containerPause(ctx context.Context, id string) error {
	res, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/pause", nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNoContent || res.StatusCode == http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		return nil
	}
	return c.apiErr(res)
}

func (c *dockerClient) containerUnpause(ctx context.Context, id string) error {
	res, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/unpause", nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNoContent || res.StatusCode == http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		return nil
	}
	return c.apiErr(res)
}

type dockerContainerInspect struct {
	ID              string                `json:"Id"`
	Name            string                `json:"Name"`
	State           dockerContainerState  `json:"State"`
	Config          dockerContainerConfig `json:"Config"`
	HostConfig      dockerHostConfig      `json:"HostConfig"`
	Mounts          []dockerInspectMount  `json:"Mounts"`
	NetworkSettings dockerNetworkSettings `json:"NetworkSettings"`
}

type dockerInspectMount struct {
	Type        string `json:"Type"`
	Name        string `json:"Name"`
	Source      string `json:"Source"`
	Destination string `json:"Destination"`
	RW          bool   `json:"RW"`
}

type dockerContainerState struct {
	Status     string `json:"Status"`
	Running    bool   `json:"Running"`
	Paused     bool   `json:"Paused"`
	Restarting bool   `json:"Restarting"`
	OOMKilled  bool   `json:"OOMKilled"`
	Dead       bool   `json:"Dead"`
	ExitCode   int    `json:"ExitCode"`
	Error      string `json:"Error"`
}

type dockerContainerConfig struct {
	Image        string              `json:"Image"`
	Env          []string            `json:"Env"`
	Labels       map[string]string   `json:"Labels"`
	ExposedPorts map[string]struct{} `json:"ExposedPorts"`
}

type dockerNetworkSettings struct {
	Ports map[string][]dockerPortBinding `json:"Ports"`
}

func (c *dockerClient) containerInspect(ctx context.Context, id string) (dockerContainerInspect, error) {
	res, err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil)
	if err != nil {
		return dockerContainerInspect{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return dockerContainerInspect{}, c.apiErr(res)
	}
	var out dockerContainerInspect
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&out); err != nil {
		return dockerContainerInspect{}, err
	}
	return out, nil
}

type dockerContainerSummary struct {
	ID     string              `json:"Id"`
	Names  []string            `json:"Names"`
	Image  string              `json:"Image"`
	State  string              `json:"State"`
	Status string              `json:"Status"`
	Labels map[string]string   `json:"Labels"`
	Ports  []dockerSummaryPort `json:"Ports"`
}

type dockerSummaryPort struct {
	IP          string `json:"IP"`
	PrivatePort int    `json:"PrivatePort"`
	PublicPort  int    `json:"PublicPort"`
	Type        string `json:"Type"`
}

func (c *dockerClient) containerList(ctx context.Context, labels []string) ([]dockerContainerSummary, error) {
	path := "/containers/json?all=1"
	if len(labels) > 0 {
		raw, err := json.Marshal(map[string][]string{"label": labels})
		if err != nil {
			return nil, err
		}
		path += "&filters=" + url.QueryEscape(string(raw))
	}
	res, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, c.apiErr(res)
	}
	var out []dockerContainerSummary
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *dockerClient) containerRemove(ctx context.Context, id string, force bool) error {
	path := "/containers/" + url.PathEscape(id)
	if force {
		path += "?force=1"
	}
	res, err := c.do(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNoContent || res.StatusCode == http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		return nil
	}
	return c.apiErr(res)
}

type dockerExecCreateRequest struct {
	User         string   `json:"User,omitempty"`
	Cmd          []string `json:"Cmd"`
	AttachStdout bool     `json:"AttachStdout"`
	AttachStderr bool     `json:"AttachStderr"`
}

type dockerExecStartRequest struct {
	Detach bool `json:"Detach"`
	Tty    bool `json:"Tty"`
}

type dockerExecInspect struct {
	ID       string `json:"ID"`
	Running  bool   `json:"Running"`
	ExitCode int    `json:"ExitCode"`
}

func (c *dockerClient) execCreate(ctx context.Context, id, user string, cmd []string) (string, error) {
	req := dockerExecCreateRequest{
		User:         user,
		Cmd:          cmd,
		AttachStdout: false,
		AttachStderr: false,
	}
	res, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/exec", req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusOK {
		return "", c.apiErr(res)
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out); err != nil {
		return "", err
	}
	if strings.TrimSpace(out.ID) == "" {
		return "", errors.New("docker exec id missing")
	}
	return out.ID, nil
}

func (c *dockerClient) execStart(ctx context.Context, execID string) error {
	res, err := c.do(ctx, http.MethodPost, "/exec/"+url.PathEscape(execID)+"/start", dockerExecStartRequest{
		Detach: false,
		Tty:    false,
	})
	if err != nil {
		return err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusNoContent {
		return c.apiErr(res)
	}
	return nil
}

func (c *dockerClient) execInspect(ctx context.Context, execID string) (dockerExecInspect, error) {
	res, err := c.do(ctx, http.MethodGet, "/exec/"+url.PathEscape(execID)+"/json", nil)
	if err != nil {
		return dockerExecInspect{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return dockerExecInspect{}, c.apiErr(res)
	}
	var out dockerExecInspect
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out); err != nil {
		return dockerExecInspect{}, err
	}
	return out, nil
}
