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
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scott/castbot/internal/desksock"
	"github.com/scott/castbot/internal/runtime"
)

type fakeDockerNetwork struct {
	req dockerNetworkCreateRequest
}

type fakeDockerVolume struct {
	req     dockerVolumeCreateRequest
	deleted bool
}

type fakeDockerContainer struct {
	id        string
	name      string
	req       dockerContainerCreateRequest
	state     dockerContainerState
	hostPort  int
	removed   bool
	pauseHits int
	stopHits  int
	startHits int
	unpHits   int
}

type fakeDockerExec struct {
	id          string
	containerID string
	req         dockerExecCreateRequest
	started     bool
	exitCode    int
}

type fakeDockerServer struct {
	mu             sync.Mutex
	srv            *httptest.Server
	networks       map[string]*fakeDockerNetwork
	volumes        map[string]*fakeDockerVolume
	containers     map[string]*fakeDockerContainer
	execs          map[string]*fakeDockerExec
	nextPort       int
	fixedPort      int
	nextID         int
	nextExecID     int
	execExitCode   int
	failCreate     string
	failStart      bool
	requireImage   bool
	images         map[string]bool
	failPullStatus int
	failPullStream string
	pullQueries    []string
	hostNCPU       int
	hostMemBytes   int64
	unmanaged      []dockerContainerSummary
	events         []string
}

func newFakeDockerServer(t *testing.T) *fakeDockerServer {
	t.Helper()
	f := &fakeDockerServer{
		networks:     map[string]*fakeDockerNetwork{},
		volumes:      map[string]*fakeDockerVolume{},
		containers:   map[string]*fakeDockerContainer{},
		execs:        map[string]*fakeDockerExec{},
		images:       map[string]bool{},
		hostNCPU:     4,
		hostMemBytes: 8 * 1024 * 1024 * 1024,
		nextPort:     49152,
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeDockerServer) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	w.Header().Set("Content-Type", "application/json")

	switch {
	case r.Method == http.MethodGet && path == "/info":
		f.mu.Lock()
		ncpu := f.hostNCPU
		mem := f.hostMemBytes
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(dockerSystemInfo{NCPU: ncpu, MemTotal: mem})

	case r.Method == http.MethodGet && strings.HasPrefix(path, "/networks/"):
		name := strings.TrimPrefix(path, "/networks/")
		f.mu.Lock()
		netw, ok := f.networks[name]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"network not found"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(dockerNetwork{
			ID:     "net-" + name,
			Name:   netw.req.Name,
			Driver: netw.req.Driver,
			Labels: netw.req.Labels,
		})

	case r.Method == http.MethodPost && path == "/networks/create":
		var req dockerNetworkCreateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"message":"bad json"}`, http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.networks[req.Name] = &fakeDockerNetwork{req: req}
		f.events = append(f.events, "network:create:"+req.Name)
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"Id":"net-`+req.Name+`"}`)

	case r.Method == http.MethodPost && path == "/volumes/create":
		var req dockerVolumeCreateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"message":"bad json"}`, http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.volumes[req.Name] = &fakeDockerVolume{req: req}
		f.events = append(f.events, "volume:create:"+req.Name)
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"Name":"`+req.Name+`"}`)

	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/volumes/"):
		name := strings.TrimPrefix(path, "/volumes/")
		f.mu.Lock()
		v, ok := f.volumes[name]
		if ok && !v.deleted {
			v.deleted = true
			f.events = append(f.events, "volume:delete:"+name)
			f.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		f.mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"volume not found"}`)

	case r.Method == http.MethodPost && path == "/images/create":
		q := r.URL.Query()
		fromImage := q.Get("fromImage")
		tag := q.Get("tag")
		f.mu.Lock()
		f.pullQueries = append(f.pullQueries, r.URL.RawQuery)
		f.events = append(f.events, "image:pull:"+fromImage+":"+tag)
		failStatus := f.failPullStatus
		failStream := f.failPullStream
		f.mu.Unlock()
		if failStatus != 0 {
			w.WriteHeader(failStatus)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "pull rejected"})
			return
		}
		if failStream != "" {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"status":"Pulling from repo"}`+"\n")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":       failStream,
				"errorDetail": map[string]string{"message": failStream},
			})
			return
		}
		ref := fromImage
		if tag != "" && !strings.Contains(fromImage, "@") {
			ref = fromImage + ":" + tag
		}
		f.mu.Lock()
		if f.images == nil {
			f.images = map[string]bool{}
		}
		f.images[ref] = true
		f.images[fromImage] = true
		f.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"status":"Pulling layer"}`+"\n"+`{"status":"Status: Downloaded newer image"}`+"\n")

	case r.Method == http.MethodPost && path == "/containers/create":
		var req dockerContainerCreateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"message":"bad json"}`, http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		if f.failCreate != "" {
			msg := f.failCreate
			f.mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": msg})
			return
		}
		if f.requireImage && !f.images[req.Image] {
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such image: " + req.Image})
			return
		}
		f.nextID++
		id := fmt.Sprintf("ctr-%04d", f.nextID)
		name := r.URL.Query().Get("name")
		f.containers[id] = &fakeDockerContainer{
			id:   id,
			name: name,
			req:  req,
			state: dockerContainerState{
				Status: "created",
			},
		}
		f.events = append(f.events, "container:create:"+id)
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"Id":"`+id+`"}`)

	case r.Method == http.MethodGet && path == "/containers/json":
		f.mu.Lock()
		out := make([]dockerContainerSummary, 0, len(f.containers)+len(f.unmanaged))
		for _, c := range f.containers {
			if c.removed {
				continue
			}
			var ports []dockerSummaryPort
			if c.state.Running && c.hostPort > 0 {
				ports = append(ports, dockerSummaryPort{
					IP:          "127.0.0.1",
					PrivatePort: DefaultHTTPPort,
					PublicPort:  c.hostPort,
					Type:        "tcp",
				})
			}
			out = append(out, dockerContainerSummary{
				ID:     c.id,
				Names:  []string{"/" + c.name},
				Image:  c.req.Image,
				State:  c.state.Status,
				Labels: c.req.Labels,
				Ports:  ports,
			})
		}
		out = append(out, f.unmanaged...)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(out)

	case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/start"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/start")
		f.mu.Lock()
		c, ok := f.containers[id]
		if !ok || c.removed {
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such container"}`)
			return
		}
		if f.failStart {
			f.mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"start failed"}`)
			return
		}
		c.startHits++
		if f.fixedPort > 0 {
			c.hostPort = f.fixedPort
		} else {
			c.hostPort = f.nextPort
			f.nextPort++
		}
		c.state = dockerContainerState{Status: "running", Running: true}
		f.events = append(f.events, "container:start:"+id)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)

	case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/stop"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/stop")
		f.mu.Lock()
		c, ok := f.containers[id]
		if !ok || c.removed {
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such container"}`)
			return
		}
		c.stopHits++
		c.hostPort = 0
		c.state = dockerContainerState{Status: "exited", ExitCode: 143}
		f.events = append(f.events, "container:stop:"+id+":t="+r.URL.Query().Get("t"))
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)

	case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/pause"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/pause")
		f.mu.Lock()
		c, ok := f.containers[id]
		if !ok || c.removed {
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such container"}`)
			return
		}
		c.pauseHits++
		c.state = dockerContainerState{Status: "paused", Running: true, Paused: true}
		f.events = append(f.events, "container:pause:"+id)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)

	case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/unpause"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/unpause")
		f.mu.Lock()
		c, ok := f.containers[id]
		if !ok || c.removed {
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such container"}`)
			return
		}
		c.unpHits++
		c.state = dockerContainerState{Status: "running", Running: true}
		f.events = append(f.events, "container:unpause:"+id)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)

	case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/json")
		f.mu.Lock()
		c, ok := f.containers[id]
		if !ok || c.removed {
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such container"}`)
			return
		}
		ports := map[string][]dockerPortBinding{}
		if c.state.Running && c.hostPort > 0 {
			ports["8080/tcp"] = []dockerPortBinding{{HostIP: "127.0.0.1", HostPort: strconv.Itoa(c.hostPort)}}
		}
		resp := dockerContainerInspect{
			ID:    c.id,
			Name:  "/" + c.name,
			State: c.state,
			Config: dockerContainerConfig{
				Image:        c.req.Image,
				Env:          c.req.Env,
				Labels:       c.req.Labels,
				ExposedPorts: c.req.ExposedPorts,
			},
			HostConfig:      c.req.HostConfig,
			NetworkSettings: dockerNetworkSettings{Ports: ports},
		}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(resp)

	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/containers/"):
		id := strings.TrimPrefix(path, "/containers/")
		f.mu.Lock()
		c, ok := f.containers[id]
		if !ok || c.removed {
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such container"}`)
			return
		}
		c.removed = true
		f.events = append(f.events, "container:delete:"+id+":force="+r.URL.Query().Get("force"))
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)

	case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/exec"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/exec")
		var req dockerExecCreateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"message":"bad json"}`, http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		c, ok := f.containers[id]
		if !ok || c.removed {
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such container"}`)
			return
		}
		f.nextExecID++
		execID := fmt.Sprintf("exec-%d", f.nextExecID)
		f.execs[execID] = &fakeDockerExec{
			id:          execID,
			containerID: id,
			req:         req,
			exitCode:    f.execExitCode,
		}
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"Id":"`+execID+`"}`)

	case r.Method == http.MethodPost && strings.HasPrefix(path, "/exec/") && strings.HasSuffix(path, "/start"):
		execID := strings.TrimSuffix(strings.TrimPrefix(path, "/exec/"), "/start")
		f.mu.Lock()
		ex, ok := f.execs[execID]
		if !ok {
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			return
		}
		ex.started = true
		f.mu.Unlock()
		w.WriteHeader(http.StatusOK)

	case r.Method == http.MethodGet && strings.HasPrefix(path, "/exec/") && strings.HasSuffix(path, "/json"):
		execID := strings.TrimSuffix(strings.TrimPrefix(path, "/exec/"), "/json")
		f.mu.Lock()
		ex, ok := f.execs[execID]
		if !ok {
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			return
		}
		resp := dockerExecInspect{
			ID:       ex.id,
			Running:  !ex.started,
			ExitCode: ex.exitCode,
		}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(resp)

	default:
		http.NotFound(w, r)
	}
}

func TestDockerHostLifecycle(t *testing.T) {
	api := newFakeDockerServer(t)
	api.unmanaged = []dockerContainerSummary{
		{
			ID:     "unmanaged-1",
			Names:  []string{"/postgres"},
			Image:  "postgres:16",
			State:  "running",
			Labels: map[string]string{"app": "other"},
		},
	}

	h, err := NewDocker(DockerOptions{
		Host:              api.srv.URL,
		CAFile:            "/etc/castbot/ca.pem",
		IdleSweepInterval: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctx := context.Background()
	var accepted Machine
	spec := CreateSpec{
		Name:       "castbot-helper-a1b2c3d4",
		AgentID:    "agent-a1b2c3d4",
		Image:      "ghcr.io/scott/castbot-runtime:v1",
		CPU:        2,
		MemoryMiB:  4096,
		Idle:       10 * time.Minute,
		HTTPPort:   DefaultHTTPPort,
		ControlURL: "https://host.docker.internal:8443",
		Bootstrap:  "boot-demo-value",
		Tags:       []string{InstanceTag("inst-1"), "custom-tag"},
		Accepted: func(m Machine) {
			accepted = m
		},
	}

	m, err := h.Create(ctx, spec)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if accepted.ID == "" || accepted.ID != m.ID {
		t.Fatalf("Accepted got %+v, want ID %q", accepted, m.ID)
	}
	if m.State != "running" || m.Region != "Docker" || m.Endpoint != "http://127.0.0.1:49152" {
		t.Fatalf("Create machine = %+v", m)
	}
	if m.CPU != 2 || m.Memory != 4096 {
		t.Fatalf("Create size = %d:%d", m.CPU, m.Memory)
	}

	// Verify network config.
	api.mu.Lock()
	netw := api.networks[defaultDockerNetwork]
	ctr := api.containers[m.ID]
	api.mu.Unlock()
	if netw == nil {
		t.Fatalf("managed network %q was not created", defaultDockerNetwork)
	}
	if netw.req.Driver != "bridge" || netw.req.Options["com.docker.network.bridge.enable_icc"] != "false" || netw.req.Labels[labelManaged] != "true" {
		t.Fatalf("unexpected network req: %+v", netw.req)
	}

	// Verify hardened container config.
	hc := ctr.req.HostConfig
	if len(hc.SecurityOpt) != 1 || hc.SecurityOpt[0] != "no-new-privileges" {
		t.Fatalf("SecurityOpt = %v", hc.SecurityOpt)
	}
	if len(hc.CapDrop) != 1 || hc.CapDrop[0] != "ALL" {
		t.Fatalf("CapDrop = %v", hc.CapDrop)
	}
	wantCaps := map[string]bool{"CHOWN": true, "DAC_OVERRIDE": true, "FOWNER": true, "SETUID": true, "SETGID": true}
	if len(hc.CapAdd) != len(wantCaps) {
		t.Fatalf("CapAdd = %v", hc.CapAdd)
	}
	for _, capName := range hc.CapAdd {
		if !wantCaps[capName] {
			t.Fatalf("unexpected CapAdd %q", capName)
		}
	}
	if hc.NanoCpus != 2_000_000_000 {
		t.Fatalf("NanoCpus = %d", hc.NanoCpus)
	}
	if hc.Memory != 4096*1024*1024 || hc.MemorySwap != hc.Memory {
		t.Fatalf("Memory = %d MemorySwap = %d", hc.Memory, hc.MemorySwap)
	}
	if hc.PidsLimit == nil || *hc.PidsLimit != 512 {
		t.Fatalf("PidsLimit = %v", hc.PidsLimit)
	}
	if hc.ShmSize != 256<<20 {
		t.Fatalf("ShmSize = %d, want 256 MiB", hc.ShmSize)
	}
	if len(hc.ExtraHosts) != 1 || hc.ExtraHosts[0] != "host.docker.internal:host-gateway" {
		t.Fatalf("ExtraHosts = %v", hc.ExtraHosts)
	}
	if len(hc.Binds) != 1 || hc.Binds[0] != "/etc/castbot/ca.pem:/run/castbot-ca.pem:ro" {
		t.Fatalf("Binds = %v", hc.Binds)
	}
	if bindings := hc.PortBindings["8080/tcp"]; len(bindings) != 1 || bindings[0].HostIP != "127.0.0.1" || bindings[0].HostPort != "" {
		t.Fatalf("PortBindings = %+v", hc.PortBindings)
	}

	// Verify env vars including CA file.
	envMap := map[string]string{}
	for _, kv := range ctr.req.Env {
		k, v, _ := strings.Cut(kv, "=")
		envMap[k] = v
	}
	if envMap["CASTBOT_URL"] != spec.ControlURL || envMap["CASTBOT_AGENT_ID"] != spec.AgentID || envMap["CASTBOT_BOOTSTRAP_TOKEN"] != spec.Bootstrap || envMap["CASTBOT_CA_FILE"] != "/run/castbot-ca.pem" {
		t.Fatalf("unexpected env keys present: %d", len(envMap))
	}

	// Verify 3 named volumes created and mounted.
	if len(hc.Mounts) != 3 {
		t.Fatalf("expected 3 mounts, got %d", len(hc.Mounts))
	}
	mountTargets := map[string]string{}
	for _, mt := range hc.Mounts {
		if mt.Type != "volume" {
			t.Fatalf("mount type = %q", mt.Type)
		}
		mountTargets[mt.Target] = mt.Source
	}
	for _, target := range []string{"/app/agent", "/app/.local", "/app/.castlet"} {
		volName := mountTargets[target]
		if !strings.HasPrefix(volName, "castbot-vol-") {
			t.Fatalf("mount %s has unexpected volume %q", target, volName)
		}
		api.mu.Lock()
		v := api.volumes[volName]
		api.mu.Unlock()
		if v == nil || v.req.Labels[labelManaged] != "true" || v.req.Labels[labelAgentID] != spec.AgentID || v.req.Labels[labelContainerName] != spec.Name {
			t.Fatalf("volume %q labels mismatch: %+v", volName, v)
		}
	}

	// Verify List filters unmanaged containers and preserves Tags.
	listed, err := h.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != m.ID {
		t.Fatalf("List = %+v", listed)
	}
	wantTags := []string{"castbot", "agent:" + spec.AgentID, InstanceTag("inst-1"), "custom-tag"}
	if strings.Join(listed[0].Tags, ",") != strings.Join(wantTags, ",") {
		t.Fatalf("List tags = %v, want %v", listed[0].Tags, wantTags)
	}

	// Verify Status reads container state.
	h.ForgetStatus(m.ID)
	st, err := h.Status(ctx, m.ID)
	if err != nil || st.State != "running" || st.Endpoint != "http://127.0.0.1:49152" {
		t.Fatalf("Status = %+v, %v", st, err)
	}

	// Verify Pause in stop mode stops container and maps exited 143 to paused.
	paused, err := h.Pause(ctx, m.ID)
	if err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if paused.State != "paused" {
		t.Fatalf("Pause state = %q", paused.State)
	}
	h.ForgetStatus(m.ID)
	stPaused, err := h.Status(ctx, m.ID)
	if err != nil || stPaused.State != "paused" {
		t.Fatalf("Status after stop = %+v, %v", stPaused, err)
	}

	// Verify Wake restarts container and picks up the NEW dynamic loopback port.
	woke, err := h.Wake(ctx, m.ID)
	if err != nil {
		t.Fatalf("Wake: %v", err)
	}
	if woke.State != "running" || woke.Endpoint != "http://127.0.0.1:49153" {
		t.Fatalf("Wake = %+v, want running on port 49153", woke)
	}

	// Verify ShareGuestRead via docker exec.
	if err := h.ShareGuestRead(ctx, m.ID); err != nil {
		t.Fatalf("ShareGuestRead: %v", err)
	}
	api.mu.Lock()
	ex := api.execs["exec-1"]
	api.mu.Unlock()
	if ex == nil || !ex.started || ex.req.User != "0" || strings.Join(ex.req.Cmd, " ") != strings.Join(shareReadArgv, " ") {
		t.Fatalf("exec = %+v", ex)
	}

	// ShareGuestRead fails on non-zero exit code and rejects invalid IDs.
	api.mu.Lock()
	api.execExitCode = 1
	api.mu.Unlock()
	if err := h.ShareGuestRead(ctx, m.ID); err == nil {
		t.Fatal("ShareGuestRead succeeded with non-zero exit code")
	}
	for _, badID := range []string{"", "pending", "ctr/bad"} {
		if err := h.ShareGuestRead(ctx, badID); err == nil {
			t.Fatalf("ShareGuestRead accepted %q", badID)
		}
	}

	// Verify Delete removes container and all 3 named volumes.
	if err := h.Delete(ctx, m.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	api.mu.Lock()
	if !ctr.removed {
		t.Fatal("container was not removed")
	}
	for _, volName := range mountTargets {
		if !api.volumes[volName].deleted {
			t.Fatalf("volume %q was not deleted", volName)
		}
	}
	api.mu.Unlock()

	// Deleting again returns nil (404 idempotency).
	if err := h.Delete(ctx, m.ID); err != nil {
		t.Fatalf("second Delete: %v", err)
	}
}

func TestDockerHostLargeShmAndSkipExtraHosts(t *testing.T) {
	api := newFakeDockerServer(t)
	h, err := NewDocker(DockerOptions{
		Host:              api.srv.URL,
		HostAddr:          "none",
		IdleSweepInterval: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })

	m, err := h.Create(context.Background(), CreateSpec{
		Name:       "castbot-large-1",
		AgentID:    "agent-large",
		Image:      "castbot-runtime:v1",
		CPU:        8,
		MemoryMiB:  16384,
		HTTPPort:   DefaultHTTPPort,
		ControlURL: "https://host.docker.internal:8443",
		Bootstrap:  "boot-demo-large",
	})
	if err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	ctr := api.containers[m.ID]
	api.mu.Unlock()
	if ctr.req.HostConfig.ShmSize != 1<<30 {
		t.Fatalf("ShmSize = %d, want 1 GiB", ctr.req.HostConfig.ShmSize)
	}
	if len(ctr.req.HostConfig.ExtraHosts) != 0 {
		t.Fatalf("ExtraHosts = %v, want empty", ctr.req.HostConfig.ExtraHosts)
	}
	if len(ctr.req.HostConfig.Binds) != 0 {
		t.Fatalf("Binds = %v, want empty when CAFile unset", ctr.req.HostConfig.Binds)
	}
}

func TestDockerHostPauseModeCgroup(t *testing.T) {
	api := newFakeDockerServer(t)
	h, err := NewDocker(DockerOptions{
		Host:              api.srv.URL,
		PauseMode:         "pause",
		IdleSweepInterval: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctx := context.Background()
	m, err := h.Create(ctx, CreateSpec{
		Name:       "castbot-cg-1",
		AgentID:    "agent-cg",
		Image:      "castbot-runtime:v1",
		ControlURL: "https://host.docker.internal:8443",
		Bootstrap:  "boot-demo-cg",
	})
	if err != nil {
		t.Fatal(err)
	}

	paused, err := h.Pause(ctx, m.ID)
	if err != nil || paused.State != "paused" {
		t.Fatalf("Pause = %+v, %v", paused, err)
	}
	woke, err := h.Wake(ctx, m.ID)
	if err != nil || woke.State != "running" {
		t.Fatalf("Wake = %+v, %v", woke, err)
	}

	api.mu.Lock()
	ctr := api.containers[m.ID]
	pauseHits, unpHits, stopHits, startHits := ctr.pauseHits, ctr.unpHits, ctr.stopHits, ctr.startHits
	api.mu.Unlock()
	if pauseHits != 1 || unpHits != 1 || stopHits != 0 || startHits != 1 {
		t.Fatalf("pause=%d unpause=%d stop=%d start=%d", pauseHits, unpHits, stopHits, startHits)
	}
}

func TestDockerHostStateMapping(t *testing.T) {
	cases := []struct {
		name      string
		in        dockerContainerState
		wantState string
	}{
		{"running", dockerContainerState{Status: "running", Running: true}, "running"},
		{"paused", dockerContainerState{Status: "paused", Running: true, Paused: true}, "paused"},
		{"created", dockerContainerState{Status: "created"}, "paused"},
		{"exited-0", dockerContainerState{Status: "exited", ExitCode: 0}, "paused"},
		{"exited-137", dockerContainerState{Status: "exited", ExitCode: 137}, "paused"},
		{"exited-143", dockerContainerState{Status: "exited", ExitCode: 143}, "paused"},
		{"oom-killed", dockerContainerState{Status: "exited", ExitCode: 137, OOMKilled: true}, "failed"},
		{"exited-error", dockerContainerState{Status: "exited", ExitCode: 1}, "failed"},
		{"dead", dockerContainerState{Status: "dead", Dead: true}, "terminated"},
		{"removing", dockerContainerState{Status: "removing"}, "terminated"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := mapDockerState(tc.in)
			if got != tc.wantState {
				t.Fatalf("mapDockerState(%+v) = %q, want %q", tc.in, got, tc.wantState)
			}
		})
	}
}

func TestDockerHostIdleSweeper(t *testing.T) {
	// Fake castlet server that holds SSE streams and desktop sockets open until closed.
	streamRelease := make(chan struct{})
	desktopRelease := make(chan struct{})
	castletSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = io.WriteString(w, ": keepalive\n\n")
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-streamRelease:
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				if fl != nil {
					fl.Flush()
				}
			}
		case "/castlet/desktop":
			conn, err := desksock.Hijack(w, r)
			if err != nil {
				return
			}
			defer conn.Close()
			select {
			case <-desktopRelease:
			case <-time.After(5 * time.Second):
			}
		case "/castlet/desktop/held":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(func() {
		close(streamRelease)
		close(desktopRelease)
		castletSrv.Close()
	})

	_, portStr, err := net.SplitHostPort(strings.TrimPrefix(castletSrv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	castletPort, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}

	api := newFakeDockerServer(t)
	api.fixedPort = castletPort

	var clockMu sync.Mutex
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}
	readNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	h, err := NewDocker(DockerOptions{
		Host:              api.srv.URL,
		IdleSweepInterval: 15 * time.Millisecond,
		Now:               readNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctx := context.Background()
	m, err := h.Create(ctx, CreateSpec{
		Name:       "castbot-idle-1",
		AgentID:    "agent-idle",
		Image:      "castbot-runtime:v1",
		Idle:       1 * time.Minute,
		ControlURL: "https://host.docker.internal:8443",
		Bootstrap:  "boot-demo-idle",
	})
	if err != nil {
		t.Fatal(err)
	}

	waitStopped := func(wantStops int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			api.mu.Lock()
			stops := api.containers[m.ID].stopHits
			api.mu.Unlock()
			if stops >= wantStops {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for stop count %d", wantStops)
	}

	// 1. Idle container pauses once clock advances past idle threshold.
	advance(2 * time.Minute)
	waitStopped(1)

	// 2. Active stream prevents auto-pause until closed.
	m, err = h.Wake(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	st, err := h.Stream(ctx, m.Endpoint, "demo-agent-tok", runtime.Send{Text: "hi", StreamID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	advance(10 * time.Minute)
	time.Sleep(60 * time.Millisecond)
	api.mu.Lock()
	stopsDuringStream := api.containers[m.ID].stopHits
	api.mu.Unlock()
	if stopsDuringStream != 1 {
		t.Fatalf("sweeper stopped container during active stream (stops=%d)", stopsDuringStream)
	}
	_ = st.Close()
	// Closing refreshes lastActive, so advancing 30s should still keep it running.
	advance(30 * time.Second)
	time.Sleep(50 * time.Millisecond)
	api.mu.Lock()
	stopsSoonAfter := api.containers[m.ID].stopHits
	api.mu.Unlock()
	if stopsSoonAfter != 1 {
		t.Fatalf("sweeper stopped too soon after stream close (stops=%d)", stopsSoonAfter)
	}
	advance(2 * time.Minute)
	waitStopped(2)

	// 3. HoldDesktop(true) prevents auto-pause until HoldDesktop(false).
	m, err = h.Wake(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.HoldDesktop(ctx, m.Endpoint, "demo-agent-tok", true); err != nil {
		t.Fatal(err)
	}
	advance(10 * time.Minute)
	time.Sleep(60 * time.Millisecond)
	api.mu.Lock()
	stopsDuringHold := api.containers[m.ID].stopHits
	api.mu.Unlock()
	if stopsDuringHold != 2 {
		t.Fatalf("sweeper stopped container during desktop hold (stops=%d)", stopsDuringHold)
	}
	if err := h.HoldDesktop(ctx, m.Endpoint, "demo-agent-tok", false); err != nil {
		t.Fatal(err)
	}
	advance(2 * time.Minute)
	waitStopped(3)

	// 4. Open DialDesktop socket prevents auto-pause until closed.
	m, err = h.Wake(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := h.DialDesktop(ctx, m.Endpoint, "demo-agent-tok")
	if err != nil {
		t.Fatal(err)
	}
	advance(10 * time.Minute)
	time.Sleep(60 * time.Millisecond)
	api.mu.Lock()
	stopsDuringDesk := api.containers[m.ID].stopHits
	api.mu.Unlock()
	if stopsDuringDesk != 3 {
		t.Fatalf("sweeper stopped container during active desktop socket (stops=%d)", stopsDuringDesk)
	}
	_ = conn.Close()
	advance(2 * time.Minute)
	waitStopped(4)
}

func TestDockerHostCachedStatusAndMeta(t *testing.T) {
	api := newFakeDockerServer(t)
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	h, err := NewDocker(DockerOptions{
		Host:              api.srv.URL,
		IdleSweepInterval: -1,
		Now:               func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })

	// Check HostMeta on DockerHost and MicroVM.
	var dp MetaProvider = h
	dMeta := dp.HostMeta()
	if dMeta.Kind != "docker" || dMeta.RegionLabel != "Docker" || dMeta.ShowPricing || !dMeta.FlexibleSizing || !dMeta.CanResizeInPlace || dMeta.HostCPU != 4 || dMeta.HostMemoryMiB != 8192 {
		t.Fatalf("DockerHost HostMeta = %+v", dMeta)
	}
	mv, err := New(Options{Token: "demo-test-token"})
	if err != nil {
		t.Fatal(err)
	}
	var mp MetaProvider = mv
	mMeta := mp.HostMeta()
	if mMeta.Kind != "microvm" || mMeta.RegionLabel != DefaultRegion || !mMeta.ShowPricing {
		t.Fatalf("MicroVM HostMeta = %+v", mMeta)
	}

	m, err := h.Create(context.Background(), CreateSpec{
		Name:       "castbot-cache-1",
		AgentID:    "agent-cache",
		Image:      "castbot-runtime:v1",
		ControlURL: "https://host.docker.internal:8443",
		Bootstrap:  "boot-demo-cache",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := h.CachedStatus(m.ID); !ok || got.State != "running" {
		t.Fatalf("CachedStatus = %+v, %v", got, ok)
	}
	now = now.Add(10 * time.Second)
	if _, ok := h.CachedStatus(m.ID); !ok {
		t.Fatal("CachedStatus expired before 30s warm window")
	}
	now = now.Add(25 * time.Second)
	if _, ok := h.CachedStatus(m.ID); ok {
		t.Fatal("CachedStatus stayed warm past 30s")
	}
	if _, err := h.Status(context.Background(), m.ID); err != nil {
		t.Fatal(err)
	}
	h.ForgetStatus(m.ID)
	if _, ok := h.CachedStatus(m.ID); ok {
		t.Fatal("ForgetStatus left cached entry")
	}
}

func TestDockerHostLoopbackValidator(t *testing.T) {
	valid := []string{
		"http://127.0.0.1:49152",
		"http://[::1]:49152",
		"http://localhost:8080",
	}
	for _, ep := range valid {
		if err := validateLoopbackEdge(ep); err != nil {
			t.Errorf("validateLoopbackEdge(%q) unexpected error: %v", ep, err)
		}
	}

	invalid := []string{
		"https://example.com",
		"https://127.0.0.1:8080",
		"http://10.0.0.5:8080",
		"http://169.254.169.254:8080",
		"http://127.0.0.1",
		"http://user:pass@127.0.0.1:8080",
		"http://127.0.0.1:8080/extra",
		"http://127.0.0.1:8080?q=1",
		"http://127.0.0.1:0",
		"http://0.0.0.0:8080",
		"",
	}
	for _, ep := range invalid {
		if err := validateLoopbackEdge(ep); err == nil {
			t.Errorf("validateLoopbackEdge(%q) accepted invalid endpoint", ep)
		}
	}

	api := newFakeDockerServer(t)
	h, err := NewDocker(DockerOptions{Host: api.srv.URL, IdleSweepInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctx := context.Background()
	for _, ep := range []string{"https://example.com", "http://10.0.0.5:8080", "http://169.254.169.254:8080"} {
		if err := h.Probe(ctx, ep, "demo-agent-tok"); err == nil {
			t.Errorf("Probe accepted %q", ep)
		}
		if _, err := h.Health(ctx, ep, "demo-agent-tok"); err == nil {
			t.Errorf("Health accepted %q", ep)
		}
		if _, err := h.Stream(ctx, ep, "demo-agent-tok", runtime.Send{Text: "hi"}); err == nil {
			t.Errorf("Stream accepted %q", ep)
		}
	}
}

func TestDockerHostCastletDelegation(t *testing.T) {
	const agentTok = "demo-agent-castlet-tok"
	sumHex := strings.Repeat("ab", 32)

	var mu sync.Mutex
	var reqCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqCount++
		mu.Unlock()
		if auth := r.Header.Get("Authorization"); auth != "" {
			t.Errorf("%s %s sent unexpected Authorization header", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("X-Cast-Authorization"); got != "Bearer "+agentTok {
			t.Errorf("%s %s X-Cast-Authorization mismatch", r.Method, r.URL.Path)
		}
		switch {
		case r.URL.Path == "/castlet/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ready":true,"version":"v4"}`)
		case r.URL.Path == "/" && r.Method == http.MethodPost:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		case r.URL.Path == "/castlet/archive" && r.Method == http.MethodGet:
			w.Header().Set(archivePartialHeader, "1")
			_, _ = io.WriteString(w, "archive-payload")
		case r.URL.Path == "/castlet/archive" && r.Method == http.MethodPut:
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"sha256":"`+sumHex+`","files":2,"memory":12,"bytes":42}`)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(srv.Close)

	api := newFakeDockerServer(t)
	h, err := NewDocker(DockerOptions{Host: api.srv.URL, IdleSweepInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctx := context.Background()
	if err := h.Probe(ctx, srv.URL, agentTok); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	ver, err := h.Health(ctx, srv.URL, agentTok)
	if err != nil || ver != "v4" {
		t.Fatalf("Health = %q, %v", ver, err)
	}
	st, err := h.Stream(ctx, srv.URL, agentTok, runtime.Send{Text: "hello", StreamID: "run-1"})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	frame, err := st.Next()
	_ = st.Close()
	if err != nil || frame.Data != "[DONE]" {
		t.Fatalf("Stream frame = %+v, err = %v", frame, err)
	}
	rc, partial, err := h.ExportArchive(ctx, srv.URL, agentTok)
	if err != nil || !partial {
		t.Fatalf("ExportArchive partial=%v err=%v", partial, err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "archive-payload" {
		t.Fatalf("ExportArchive body = %q", body)
	}
	rec, err := h.PutArchive(ctx, srv.URL, agentTok, bytes.NewReader(body), 1024, true)
	if err != nil || rec.Files != 2 || rec.Bytes != 42 {
		t.Fatalf("PutArchive = %+v, %v", rec, err)
	}
	mu.Lock()
	gotReqs := reqCount
	mu.Unlock()
	if gotReqs != 5 {
		t.Fatalf("expected 5 castlet requests, got %d", gotReqs)
	}
}

func TestDockerHostUnixSocketAndCleanupOnFailure(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "docker.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeDockerServer{
		networks:   map[string]*fakeDockerNetwork{},
		volumes:    map[string]*fakeDockerVolume{},
		containers: map[string]*fakeDockerContainer{},
		execs:      map[string]*fakeDockerExec{},
		nextPort:   50000,
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)

	// Verify both unix:// prefix and bare socket path work.
	for _, hostOpt := range []string{"unix://" + sockPath, sockPath} {
		h, err := NewDocker(DockerOptions{Host: hostOpt, IdleSweepInterval: -1})
		if err != nil {
			t.Fatalf("NewDocker(%q): %v", hostOpt, err)
		}
		listed, err := h.List(context.Background())
		_ = h.Close()
		if err != nil || len(listed) != 0 {
			t.Fatalf("List(%q) = %v, %v", hostOpt, listed, err)
		}
	}

	// Verify bootstrap token is redacted from Docker error responses and volumes are cleaned up.
	const demoBoot = "boot-never-echo-this"
	f.mu.Lock()
	f.failCreate = "bad env CASTBOT_BOOTSTRAP_TOKEN=" + demoBoot
	f.mu.Unlock()

	h, err := NewDocker(DockerOptions{Host: "unix://" + sockPath, IdleSweepInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })

	_, err = h.Create(context.Background(), CreateSpec{
		Name:       "castbot-fail-1",
		AgentID:    "agent-fail",
		Image:      "castbot-runtime:v1",
		ControlURL: "https://host.docker.internal:8443",
		Bootstrap:  demoBoot,
	})
	if err == nil {
		t.Fatal("expected Create error")
	}
	if strings.Contains(err.Error(), demoBoot) {
		t.Fatalf("error leaked bootstrap value: %v", err)
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("expected redacted marker in error: %v", err)
	}

	f.mu.Lock()
	volCount := len(f.volumes)
	for name, v := range f.volumes {
		if !v.deleted {
			t.Errorf("volume %q leaked after failed Create", name)
		}
	}
	f.mu.Unlock()
	if volCount != 3 {
		t.Fatalf("expected 3 created-then-cleaned volumes, got %d", volCount)
	}
}

func TestDockerAPIErrorUnwrapsNotFound(t *testing.T) {
	api := newFakeDockerServer(t)
	h, err := NewDocker(DockerOptions{Host: api.srv.URL, IdleSweepInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })

	_, err = h.Status(context.Background(), "missing-id")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Status missing got %v, want ErrNotFound", err)
	}
}

func TestSplitImageRef(t *testing.T) {
	cases := []struct {
		in       string
		wantRepo string
		wantTag  string
	}{
		{"ghcr.io/scott/castbot-runtime:ce7be9e", "ghcr.io/scott/castbot-runtime", "ce7be9e"},
		{"localhost:5000/castbot-runtime:v1", "localhost:5000/castbot-runtime", "v1"},
		{"localhost:5000/castbot-runtime", "localhost:5000/castbot-runtime", "latest"},
		{"ubuntu", "ubuntu", "latest"},
		{"ghcr.io/scott/castbot-runtime@sha256:deadbeef", "ghcr.io/scott/castbot-runtime@sha256:deadbeef", ""},
		{"  ", "", ""},
	}
	for _, tc := range cases {
		repo, tag := splitImageRef(tc.in)
		if repo != tc.wantRepo || tag != tc.wantTag {
			t.Errorf("splitImageRef(%q) = (%q, %q), want (%q, %q)", tc.in, repo, tag, tc.wantRepo, tc.wantTag)
		}
	}
}

func TestDockerHostCreateAutoPullsMissingImage(t *testing.T) {
	api := newFakeDockerServer(t)
	api.requireImage = true

	h, err := NewDocker(DockerOptions{Host: api.srv.URL, IdleSweepInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })

	m, err := h.Create(context.Background(), CreateSpec{
		Name:       "castbot-pull-1",
		AgentID:    "agent-pull-1",
		Image:      "ghcr.io/scott/castbot-runtime:ce7be9e",
		ControlURL: "https://host.docker.internal:8443",
		Bootstrap:  "boot-demo",
	})
	if err != nil {
		t.Fatalf("Create with missing image: %v", err)
	}
	if m.State != "running" || m.ID == "" {
		t.Fatalf("unexpected machine: %+v", m)
	}

	api.mu.Lock()
	pulls := append([]string(nil), api.pullQueries...)
	api.mu.Unlock()
	if len(pulls) != 1 {
		t.Fatalf("expected 1 image pull, got %d (%v)", len(pulls), pulls)
	}
	if !strings.Contains(pulls[0], "fromImage=ghcr.io%2Fscott%2Fcastbot-runtime") || !strings.Contains(pulls[0], "tag=ce7be9e") {
		t.Fatalf("unexpected pull query: %q", pulls[0])
	}
}

func TestDockerHostCreateAutoPullFailureCleansUpVolumes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		streamErr  string
		wantSubstr string
	}{
		{name: "stream error", streamErr: "manifest unknown", wantSubstr: "manifest unknown"},
		{name: "http error", status: http.StatusNotFound, wantSubstr: "pull rejected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeDockerServer(t)
			api.requireImage = true
			api.failPullStatus = tc.status
			api.failPullStream = tc.streamErr

			h, err := NewDocker(DockerOptions{Host: api.srv.URL, IdleSweepInterval: -1})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Close() })

			_, err = h.Create(context.Background(), CreateSpec{
				Name:       "castbot-pull-fail",
				AgentID:    "agent-pull-fail",
				Image:      "ghcr.io/scott/castbot-runtime:missing",
				ControlURL: "https://host.docker.internal:8443",
				Bootstrap:  "boot-demo",
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("Create err = %v, want substring %q", err, tc.wantSubstr)
			}

			api.mu.Lock()
			volCount := len(api.volumes)
			for name, v := range api.volumes {
				if !v.deleted {
					t.Errorf("volume %q leaked after failed pull", name)
				}
			}
			api.mu.Unlock()
			if volCount != 3 {
				t.Fatalf("expected 3 cleaned volumes, got %d", volCount)
			}
		})
	}
}

func TestDockerHostUnlimitedCreateAndInPlaceResize(t *testing.T) {
	api := newFakeDockerServer(t)
	h, err := NewDocker(DockerOptions{
		Host:              api.srv.URL,
		CAFile:            "/etc/castbot/ca.pem",
		IdleSweepInterval: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })

	ctx := context.Background()
	// Create with unlimited CPU and memory (0:0 shared host).
	m, err := h.Create(ctx, CreateSpec{
		Name:            "castbot-flex-1",
		AgentID:         "agent-flex-1",
		Image:           "ghcr.io/scott/castbot-runtime:v1",
		CPUUnlimited:    true,
		MemoryUnlimited: true,
		ControlURL:      "https://host.docker.internal:8443",
		Bootstrap:       "boot-demo",
	})
	if err != nil {
		t.Fatalf("Create unlimited: %v", err)
	}
	if m.CPU != 0 || m.Memory != 0 {
		t.Fatalf("unlimited create got CPU=%d Memory=%d, want 0/0", m.CPU, m.Memory)
	}
	api.mu.Lock()
	c1 := api.containers[m.ID]
	api.mu.Unlock()
	if c1.req.HostConfig.NanoCpus != 0 || c1.req.HostConfig.Memory != 0 || c1.req.HostConfig.ShmSize != dockerShmLarge {
		t.Fatalf("unlimited HostConfig = %+v", c1.req.HostConfig)
	}

	// Resize running container to capped 2 vCPU / 4 GiB, keeping all 3 volumes intact.
	m2, err := h.Resize(ctx, m.ID, 2, 4096)
	if err != nil {
		t.Fatalf("Resize running -> capped: %v", err)
	}
	if m2.State != "running" || m2.CPU != 2 || m2.Memory != 4096 || m2.Endpoint == "" {
		t.Fatalf("resized machine = %+v", m2)
	}
	api.mu.Lock()
	c2 := api.containers[m2.ID]
	for vname, v := range api.volumes {
		if v.deleted {
			t.Errorf("volume %q was deleted during Resize", vname)
		}
	}
	api.mu.Unlock()
	if c2.req.HostConfig.NanoCpus != 2_000_000_000 || c2.req.HostConfig.Memory != 4096*1024*1024 || len(c2.req.HostConfig.Mounts) != 3 {
		t.Fatalf("resized HostConfig = %+v", c2.req.HostConfig)
	}

	// Pause, then resize back to unlimited (0:0) while paused; container stays paused.
	if _, err := h.Pause(ctx, m2.ID); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	m3, err := h.Resize(ctx, m2.ID, 0, 0)
	if err != nil {
		t.Fatalf("Resize paused -> unlimited: %v", err)
	}
	if m3.State != "paused" || m3.CPU != 0 || m3.Memory != 0 {
		t.Fatalf("paused resized machine = %+v", m3)
	}
	api.mu.Lock()
	c3 := api.containers[m3.ID]
	api.mu.Unlock()
	if c3.req.HostConfig.NanoCpus != 0 || c3.req.HostConfig.Memory != 0 || c3.req.HostConfig.ShmSize != dockerShmLarge {
		t.Fatalf("unlimited resized HostConfig = %+v", c3.req.HostConfig)
	}
}
