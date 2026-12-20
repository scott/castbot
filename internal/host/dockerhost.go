package host

import (
	"context"
	"crypto/rand"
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
	"sync"
	"time"

	"github.com/scott/castbot/internal/desksock"
	"github.com/scott/castbot/internal/runtime"
)

const (
	defaultDockerNetwork           = "castbot-agents"
	defaultHostAddr                = "host.docker.internal:host-gateway"
	defaultIdleSweepInterval       = 30 * time.Second
	dockerStopTimeoutSec           = 10
	dockerPidsLimit          int64 = 512
	dockerShmSmall           int64 = 256 << 20
	dockerShmLarge           int64 = 1 << 30
	dockerLargeShmMinMiB           = 8192

	labelManaged       = "castbot.managed"
	labelName          = "castbot.name"
	labelAgentID       = "castbot.agent_id"
	labelContainerName = "castbot.container_name"
	labelTags          = "castbot.tags"
	labelIdleSeconds   = "castbot.idle_seconds"
	labelCPU           = "castbot.cpu"
	labelMemoryMiB     = "castbot.memory_mib"
	labelVolumes       = "castbot.volumes"
)

// DockerOptions configures a production DockerHost.
type DockerOptions struct {
	// Host is a Docker socket path or DOCKER_HOST URL.
	// Empty defaults to $DOCKER_HOST or /var/run/docker.sock.
	Host string
	// Network is the managed bridge network name. Empty defaults to "castbot-agents".
	Network string
	// CAFile is an optional host path to a CA PEM mounted read-only at /run/castbot-ca.pem.
	CAFile string
	// HostAddr is the ExtraHosts gateway mapping. Empty defaults to
	// "host.docker.internal:host-gateway". Set to "none" or "-" to skip ExtraHosts.
	HostAddr string
	// PauseMode is "stop" (default) or "pause".
	PauseMode string
	// IdleSweepInterval controls how often idle containers are checked.
	// Zero defaults to 30s. Negative values disable background sweeping.
	IdleSweepInterval time.Duration
	// HTTPClient overrides the HTTP client used for Docker Engine API calls.
	HTTPClient *http.Client
	// Now overrides time.Now for status caching and idle tracking.
	Now func() time.Time
}

type containerActivity struct {
	id             string
	endpoint       string
	idle           time.Duration
	lastActive     time.Time
	activeStreams  int
	activeDesktops int
	desktopHeld    bool
	running        bool
	volumes        []string
}

// DockerHost is an AgentHost backed by the local Docker Engine API.
type DockerHost struct {
	api       *dockerClient
	network   string
	caFile    string
	hostAddr  string
	pauseMode string
	now       func() time.Time

	edge   *http.Client
	stream *http.Client
	long   *http.Client

	statusMu sync.Mutex
	cache    map[string]statusHit

	actMu      sync.Mutex
	activity   map[string]*containerActivity
	byEndpoint map[string]string

	opMu    sync.Mutex
	opLocks map[string]*sync.Mutex

	infoMu     sync.Mutex
	infoLoaded bool
	hostCPU    int
	hostMemMiB int

	sweepCancel context.CancelFunc
	closeOnce   sync.Once
	wg          sync.WaitGroup
}

var (
	_ AgentHost     = (*DockerHost)(nil)
	_ StateCopier   = (*DockerHost)(nil)
	_ PartialCopier = (*DockerHost)(nil)
	_ GuestSharer   = (*DockerHost)(nil)
	_ MetaProvider  = (*DockerHost)(nil)
	_ Resizer       = (*DockerHost)(nil)
)

// NewDocker creates a DockerHost and starts its background idle sweeper unless disabled.
func NewDocker(opt DockerOptions) (*DockerHost, error) {
	api, err := newDockerClient(opt.Host, opt.HTTPClient)
	if err != nil {
		return nil, err
	}
	network := strings.TrimSpace(opt.Network)
	if network == "" {
		network = defaultDockerNetwork
	}
	hostAddr := strings.TrimSpace(opt.HostAddr)
	switch hostAddr {
	case "":
		hostAddr = defaultHostAddr
	case "none", "-":
		hostAddr = ""
	}
	pauseMode := strings.ToLower(strings.TrimSpace(opt.PauseMode))
	if pauseMode == "" {
		pauseMode = "stop"
	}
	if pauseMode != "stop" && pauseMode != "pause" {
		return nil, fmt.Errorf("invalid pause mode %q", opt.PauseMode)
	}
	nowFn := opt.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	sweepInterval := opt.IdleSweepInterval
	if sweepInterval == 0 {
		sweepInterval = defaultIdleSweepInterval
	}

	sweepCtx, sweepCancel := context.WithCancel(context.Background())
	d := &DockerHost{
		api:         api,
		network:     network,
		caFile:      strings.TrimSpace(opt.CAFile),
		hostAddr:    hostAddr,
		pauseMode:   pauseMode,
		now:         nowFn,
		edge:        newEdgeHTTPClient(),
		stream:      newStreamHTTPClient(),
		long:        newLongHTTPClient(),
		cache:       map[string]statusHit{},
		activity:    map[string]*containerActivity{},
		byEndpoint:  map[string]string{},
		sweepCancel: sweepCancel,
	}
	if sweepInterval > 0 {
		d.wg.Add(1)
		go d.sweepLoop(sweepCtx, sweepInterval)
	}
	return d, nil
}

// Close stops the background idle sweeper and releases idle HTTP connections.
func (d *DockerHost) Close() error {
	if d == nil {
		return nil
	}
	d.closeOnce.Do(func() {
		if d.sweepCancel != nil {
			d.sweepCancel()
		}
		d.wg.Wait()
		d.api.closeIdle()
		if d.edge != nil {
			d.edge.CloseIdleConnections()
		}
		if d.stream != nil {
			d.stream.CloseIdleConnections()
		}
		if d.long != nil {
			d.long.CloseIdleConnections()
		}
	})
	return nil
}

// HostMeta reports Docker host metadata and detected host capacity for display.
func (d *DockerHost) HostMeta() HostInfo {
	hostCPU, hostMemMiB := d.hostCapacity()
	return HostInfo{
		Kind:             "docker",
		RegionLabel:      "Docker",
		ShowPricing:      false,
		FlexibleSizing:   true,
		CanResizeInPlace: true,
		HostCPU:          hostCPU,
		HostMemoryMiB:    hostMemMiB,
		PauseMode:        d.pauseMode,
	}
}

func (d *DockerHost) hostCapacity() (cpu, memMiB int) {
	d.infoMu.Lock()
	if d.infoLoaded {
		cpu, memMiB = d.hostCPU, d.hostMemMiB
		d.infoMu.Unlock()
		return cpu, memMiB
	}
	d.infoMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	info, err := d.api.systemInfo(ctx)
	if err != nil {
		return 0, 0
	}
	gotCPU := info.NCPU
	if gotCPU < 0 {
		gotCPU = 0
	}
	gotMem := int(info.MemTotal / (1024 * 1024))
	if gotMem < 0 {
		gotMem = 0
	}
	d.infoMu.Lock()
	if !d.infoLoaded && (gotCPU > 0 || gotMem > 0) {
		d.hostCPU = gotCPU
		d.hostMemMiB = gotMem
		d.infoLoaded = true
	}
	cpu, memMiB = d.hostCPU, d.hostMemMiB
	d.infoMu.Unlock()
	return cpu, memMiB
}

func (d *DockerHost) castlet() *castletClient {
	return &castletClient{
		edge:         d.edge,
		stream:       d.stream,
		long:         d.long,
		validateEdge: validateLoopbackEdge,
		edgeHeaders: func(h http.Header, agentToken string) {
			h.Set("X-Cast-Authorization", "Bearer "+agentToken)
		},
		dialDesktop: desksock.Dial,
	}
}

func validateLoopbackEdge(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil {
		return errors.New("machine endpoint is invalid")
	}
	if u.Scheme != "http" || u.User != nil || u.Opaque != "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("machine endpoint is invalid")
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil || port == "" {
		return errors.New("machine endpoint is invalid")
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 || strconv.Itoa(p) != port {
		return errors.New("machine endpoint is invalid")
	}
	switch strings.ToLower(host) {
	case "127.0.0.1", "::1", "localhost":
		return nil
	default:
		return errors.New("machine endpoint is invalid")
	}
}

// Create provisions a hardened Docker container with three named volumes on the
// managed isolated bridge network, starts it, and returns its published loopback endpoint.
func (d *DockerHost) Create(ctx context.Context, spec CreateSpec) (Machine, error) {
	if err := validateDockerSpec(spec); err != nil {
		return Machine{}, err
	}
	cpu := spec.CPU
	if spec.CPUUnlimited {
		cpu = 0
	} else if cpu <= 0 {
		cpu = DefaultCPU
	}
	memMiB := spec.MemoryMiB
	if spec.MemoryUnlimited {
		memMiB = 0
	} else if memMiB <= 0 {
		memMiB = DefaultMemoryMiB
	}
	httpPort := spec.HTTPPort
	if httpPort <= 0 {
		httpPort = DefaultHTTPPort
	}
	idle := spec.Idle
	if idle <= 0 {
		idle = DefaultIdle
	}

	if err := d.ensureNetwork(ctx); err != nil {
		return Machine{}, err
	}

	volSuffix, err := volumeInstanceID(spec.AgentID)
	if err != nil {
		return Machine{}, err
	}
	volTargets := []struct {
		name   string
		target string
	}{
		{name: "castbot-vol-" + volSuffix + "-agent", target: "/app/agent"},
		{name: "castbot-vol-" + volSuffix + "-local", target: "/app/.local"},
		{name: "castbot-vol-" + volSuffix + "-castlet", target: "/app/.castlet"},
	}

	volLabels := map[string]string{
		labelManaged:       "true",
		labelAgentID:       spec.AgentID,
		labelContainerName: spec.Name,
	}
	createdVols := make([]string, 0, len(volTargets))
	cleanup := func(containerID string) {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if containerID != "" {
			_ = d.api.containerRemove(cctx, containerID, true)
			d.forget(containerID)
			d.untrack(containerID)
		}
		for _, v := range createdVols {
			_ = d.api.volumeRemove(cctx, v)
		}
	}

	mounts := make([]dockerMount, 0, len(volTargets))
	for _, vt := range volTargets {
		if err := d.api.volumeCreate(ctx, dockerVolumeCreateRequest{
			Name:   vt.name,
			Labels: volLabels,
		}); err != nil {
			cleanup("")
			return Machine{}, err
		}
		createdVols = append(createdVols, vt.name)
		mounts = append(mounts, dockerMount{
			Type:   "volume",
			Source: vt.name,
			Target: vt.target,
		})
	}

	tags := machineTags(spec)
	tagsJSON, err := json.Marshal(tags)
	if err != nil {
		cleanup("")
		return Machine{}, err
	}

	env := []string{
		"CASTBOT_URL=" + spec.ControlURL,
		"CASTBOT_AGENT_ID=" + spec.AgentID,
		"CASTBOT_BOOTSTRAP_TOKEN=" + spec.Bootstrap,
	}
	var binds []string
	if d.caFile != "" {
		env = append(env, "CASTBOT_CA_FILE=/run/castbot-ca.pem")
		binds = []string{d.caFile + ":/run/castbot-ca.pem:ro"}
	}

	portKey := fmt.Sprintf("%d/tcp", httpPort)
	pids := dockerPidsLimit
	shmSize := dockerShmSizeFor(memMiB)
	memBytes := int64(memMiB) * 1024 * 1024

	hc := dockerHostConfig{
		Binds:  binds,
		Mounts: mounts,
		PortBindings: map[string][]dockerPortBinding{
			portKey: {{HostIP: "127.0.0.1", HostPort: ""}},
		},
		NetworkMode: d.network,
		SecurityOpt: []string{"no-new-privileges"},
		CapDrop:     []string{"ALL"},
		CapAdd:      []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "SETUID", "SETGID"},
		NanoCpus:    int64(cpu) * 1_000_000_000,
		Memory:      memBytes,
		MemorySwap:  memBytes,
		PidsLimit:   &pids,
		ShmSize:     shmSize,
	}
	if d.hostAddr != "" {
		hc.ExtraHosts = []string{d.hostAddr}
	}

	createReq := dockerContainerCreateRequest{
		Image: spec.Image,
		Env:   env,
		Labels: map[string]string{
			labelManaged:     "true",
			labelName:        spec.Name,
			labelAgentID:     spec.AgentID,
			labelTags:        string(tagsJSON),
			labelIdleSeconds: strconv.Itoa(int(idle / time.Second)),
			labelCPU:         strconv.Itoa(cpu),
			labelMemoryMiB:   strconv.Itoa(memMiB),
			labelVolumes:     strings.Join(createdVols, ","),
		},
		ExposedPorts: map[string]struct{}{
			portKey: {},
		},
		HostConfig: hc,
		NetworkingConfig: &dockerNetworkingConfig{
			EndpointsConfig: map[string]dockerEndpointSettings{
				d.network: {},
			},
		},
	}

	containerID, err := d.api.containerCreate(ctx, spec.Name, createReq, spec.Bootstrap)
	if errors.Is(err, ErrNotFound) {
		if pullErr := d.api.imagePull(ctx, spec.Image); pullErr != nil {
			cleanup("")
			return Machine{}, pullErr
		}
		containerID, err = d.api.containerCreate(ctx, spec.Name, createReq, spec.Bootstrap)
	}
	if err != nil {
		cleanup("")
		return Machine{}, err
	}

	if spec.Accepted != nil {
		spec.Accepted(Machine{
			ID:     containerID,
			Name:   spec.Name,
			State:  "creating",
			Image:  spec.Image,
			Region: "Docker",
			CPU:    cpu,
			Memory: memMiB,
			Tags:   append([]string(nil), tags...),
		})
	}

	if err := d.api.containerStart(ctx, containerID); err != nil {
		cleanup(containerID)
		return Machine{}, err
	}

	m, _, err := d.inspectRunning(ctx, containerID, httpPort)
	if err != nil {
		cleanup(containerID)
		return Machine{}, err
	}
	if m.State == "failed" || m.State == "terminated" {
		cleanup(containerID)
		return m, &Failed{Reason: m.Failure}
	}

	d.remember(m)
	d.trackRunning(m.ID, m.Endpoint, idle, createdVols)
	return m, nil
}

func (d *DockerHost) ensureNetwork(ctx context.Context) error {
	_, err := d.api.networkInspect(ctx, d.network)
	if err == nil {
		return nil
	}
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	err = d.api.networkCreate(ctx, dockerNetworkCreateRequest{
		Name:           d.network,
		Driver:         "bridge",
		CheckDuplicate: true,
		Options: map[string]string{
			"com.docker.network.bridge.enable_icc": "false",
		},
		Labels: map[string]string{
			labelManaged: "true",
		},
	})
	if err != nil {
		var apiErr *dockerAPIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict {
			return nil
		}
		return err
	}
	return nil
}

func (d *DockerHost) inspectRunning(ctx context.Context, id string, httpPort int) (Machine, time.Duration, error) {
	if httpPort <= 0 {
		httpPort = DefaultHTTPPort
	}
	var last Machine
	var idle time.Duration
	for attempt := 0; attempt < 10; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(25 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return Machine{}, 0, ctx.Err()
			case <-timer.C:
			}
		}
		info, err := d.api.containerInspect(ctx, id)
		if err != nil {
			return Machine{}, 0, err
		}
		last = machineFromInspect(info, httpPort)
		idle = parseIdleLabel(info.Config.Labels)
		if last.State != "running" || last.Endpoint != "" || last.AddressRejected {
			return last, idle, nil
		}
	}
	return last, idle, nil
}

// Status inspects the container via the Docker Engine API without calling the guest.
func (d *DockerHost) Status(ctx context.Context, id string) (Machine, error) {
	if strings.TrimSpace(id) == "" || id == "pending" {
		return Machine{}, errors.New("missing machine id")
	}
	if m, ok := d.cached(id); ok {
		return m, nil
	}
	info, err := d.api.containerInspect(ctx, id)
	if err != nil {
		return Machine{}, err
	}
	m := machineFromInspect(info, DefaultHTTPPort)
	d.remember(m)
	d.syncObserved(m, parseIdleLabel(info.Config.Labels), parseVolumesLabel(info.Config.Labels))
	return m, nil
}

func (d *DockerHost) containerLock(id string) *sync.Mutex {
	d.opMu.Lock()
	defer d.opMu.Unlock()
	if d.opLocks == nil {
		d.opLocks = map[string]*sync.Mutex{}
	}
	mu := d.opLocks[id]
	if mu == nil {
		mu = &sync.Mutex{}
		d.opLocks[id] = mu
	}
	return mu
}

// Wake starts a stopped container or unpauses a cgroup-paused container, then
// inspects the live published loopback port and resets idle tracking.
func (d *DockerHost) Wake(ctx context.Context, id string) (Machine, error) {
	if strings.TrimSpace(id) == "" || id == "pending" {
		return Machine{}, errors.New("missing machine id")
	}
	mu := d.containerLock(id)
	mu.Lock()
	defer mu.Unlock()
	d.forget(id)
	info, err := d.api.containerInspect(ctx, id)
	if err != nil {
		return Machine{}, err
	}
	switch {
	case info.State.Paused:
		if err := d.api.containerUnpause(ctx, id); err != nil {
			return Machine{}, err
		}
	case !info.State.Running:
		if err := d.api.containerStart(ctx, id); err != nil {
			return Machine{}, err
		}
	}
	m, idle, err := d.inspectRunning(ctx, id, DefaultHTTPPort)
	if err != nil {
		return Machine{}, err
	}
	d.remember(m)
	d.trackRunning(m.ID, m.Endpoint, idle, parseVolumesLabel(info.Config.Labels))
	return m, nil
}

// Pause stops or cgroup-pauses the container according to PauseMode.
func (d *DockerHost) Pause(ctx context.Context, id string) (Machine, error) {
	if strings.TrimSpace(id) == "" || id == "pending" {
		return Machine{}, errors.New("missing machine id")
	}
	mu := d.containerLock(id)
	mu.Lock()
	defer mu.Unlock()
	return d.pauseLocked(ctx, id)
}

func (d *DockerHost) pauseLocked(ctx context.Context, id string) (Machine, error) {
	d.forget(id)
	if d.pauseMode == "pause" {
		if err := d.api.containerPause(ctx, id); err != nil {
			return Machine{}, err
		}
	} else {
		if err := d.api.containerStop(ctx, id, dockerStopTimeoutSec); err != nil {
			return Machine{}, err
		}
	}
	info, err := d.api.containerInspect(ctx, id)
	if err != nil {
		return Machine{}, err
	}
	m := machineFromInspect(info, DefaultHTTPPort)
	m.State = "paused"
	d.remember(m)
	d.markPaused(id)
	return m, nil
}

// Resize updates CPU and memory limits on an existing Docker container by
// recreating it in place on the exact same named volumes (no archive copy).
// Zero cpu or memoryMiB removes that limit (shared host resources).
func (d *DockerHost) Resize(ctx context.Context, id string, cpu, memoryMiB int) (Machine, error) {
	if strings.TrimSpace(id) == "" || id == "pending" {
		return Machine{}, errors.New("missing machine id")
	}
	if cpu < 0 || cpu > MaxFlexCPU || memoryMiB < 0 || memoryMiB > MaxFlexMemoryMiB || (memoryMiB > 0 && memoryMiB < MinFlexMemoryMiB) {
		return Machine{}, errors.New("machine resource limits are invalid")
	}
	mu := d.containerLock(id)
	mu.Lock()
	defer mu.Unlock()

	info, err := d.api.containerInspect(ctx, id)
	if err != nil {
		return Machine{}, err
	}
	wasRunning := info.State.Running && !info.State.Paused
	wasPaused := info.State.Paused
	containerName := strings.TrimPrefix(strings.TrimSpace(info.Name), "/")
	if containerName == "" {
		containerName = strings.TrimSpace(info.Config.Labels[labelName])
	}
	vols := parseVolumesLabel(info.Config.Labels)
	idle := parseIdleLabel(info.Config.Labels)

	buildReq := func(targetCPU, targetMemMiB int) dockerContainerCreateRequest {
		labels := make(map[string]string, len(info.Config.Labels)+2)
		for k, v := range info.Config.Labels {
			labels[k] = v
		}
		labels[labelCPU] = strconv.Itoa(targetCPU)
		labels[labelMemoryMiB] = strconv.Itoa(targetMemMiB)

		mounts := rebuildVolumeMounts(vols, info.Mounts)
		binds := append([]string(nil), info.HostConfig.Binds...)
		if len(binds) == 0 && d.caFile != "" {
			binds = []string{d.caFile + ":/run/castbot-ca.pem:ro"}
		}
		portKey := fmt.Sprintf("%d/tcp", DefaultHTTPPort)
		exposed := info.Config.ExposedPorts
		if len(exposed) == 0 {
			exposed = map[string]struct{}{portKey: {}}
		}
		portBindings := info.HostConfig.PortBindings
		if len(portBindings) == 0 {
			portBindings = map[string][]dockerPortBinding{
				portKey: {{HostIP: "127.0.0.1", HostPort: ""}},
			}
		} else {
			cloned := make(map[string][]dockerPortBinding, len(portBindings))
			for k := range portBindings {
				cloned[k] = []dockerPortBinding{{HostIP: "127.0.0.1", HostPort: ""}}
			}
			portBindings = cloned
		}
		netMode := strings.TrimSpace(info.HostConfig.NetworkMode)
		if netMode == "" {
			netMode = d.network
		}
		extraHosts := append([]string(nil), info.HostConfig.ExtraHosts...)
		if len(extraHosts) == 0 && d.hostAddr != "" {
			extraHosts = []string{d.hostAddr}
		}
		secOpt := append([]string(nil), info.HostConfig.SecurityOpt...)
		if len(secOpt) == 0 {
			secOpt = []string{"no-new-privileges"}
		}
		capDrop := append([]string(nil), info.HostConfig.CapDrop...)
		if len(capDrop) == 0 {
			capDrop = []string{"ALL"}
		}
		capAdd := append([]string(nil), info.HostConfig.CapAdd...)
		if len(capAdd) == 0 {
			capAdd = []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "SETUID", "SETGID"}
		}
		pids := dockerPidsLimit
		if info.HostConfig.PidsLimit != nil && *info.HostConfig.PidsLimit > 0 {
			pids = *info.HostConfig.PidsLimit
		}
		memBytes := int64(targetMemMiB) * 1024 * 1024
		return dockerContainerCreateRequest{
			Image:        info.Config.Image,
			Env:          append([]string(nil), info.Config.Env...),
			Labels:       labels,
			ExposedPorts: exposed,
			HostConfig: dockerHostConfig{
				Binds:        binds,
				Mounts:       mounts,
				PortBindings: portBindings,
				ExtraHosts:   extraHosts,
				NetworkMode:  netMode,
				SecurityOpt:  secOpt,
				CapDrop:      capDrop,
				CapAdd:       capAdd,
				NanoCpus:     int64(targetCPU) * 1_000_000_000,
				Memory:       memBytes,
				MemorySwap:   memBytes,
				PidsLimit:    &pids,
				ShmSize:      dockerShmSizeFor(targetMemMiB),
			},
			NetworkingConfig: &dockerNetworkingConfig{
				EndpointsConfig: map[string]dockerEndpointSettings{
					netMode: {},
				},
			},
		}
	}

	oldCPU := parseIntLabel(info.Config.Labels, labelCPU, DefaultCPU)
	oldMem := parseIntLabel(info.Config.Labels, labelMemoryMiB, DefaultMemoryMiB)
	newReq := buildReq(cpu, memoryMiB)
	oldReq := buildReq(oldCPU, oldMem)

	if wasPaused {
		_ = d.api.containerUnpause(ctx, id)
	}
	if wasRunning || wasPaused {
		_ = d.api.containerStop(ctx, id, dockerStopTimeoutSec)
	}
	if err := d.api.containerRemove(ctx, id, true); err != nil && !errors.Is(err, ErrNotFound) {
		return Machine{}, err
	}
	d.forget(id)
	d.untrack(id)

	rollback := func() {
		rctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if rid, rerr := d.api.containerCreate(rctx, containerName, oldReq); rerr == nil {
			if wasRunning {
				_ = d.api.containerStart(rctx, rid)
			}
		}
	}

	newID, err := d.api.containerCreate(ctx, containerName, newReq)
	if err != nil {
		rollback()
		return Machine{}, err
	}

	if wasRunning {
		if err := d.api.containerStart(ctx, newID); err != nil {
			_ = d.api.containerRemove(ctx, newID, true)
			rollback()
			return Machine{}, err
		}
		m, obsIdle, err := d.inspectRunning(ctx, newID, DefaultHTTPPort)
		if err != nil {
			return Machine{}, err
		}
		d.remember(m)
		d.trackRunning(m.ID, m.Endpoint, obsIdle, vols)
		return m, nil
	}

	newInfo, err := d.api.containerInspect(ctx, newID)
	if err != nil {
		return Machine{}, err
	}
	m := machineFromInspect(newInfo, DefaultHTTPPort)
	m.State = "paused"
	d.remember(m)
	d.syncObserved(m, idle, vols)
	return m, nil
}

func dockerShmSizeFor(memMiB int) int64 {
	if memMiB == 0 || memMiB >= dockerLargeShmMinMiB {
		return dockerShmLarge
	}
	return dockerShmSmall
}

func rebuildVolumeMounts(vols []string, existing []dockerInspectMount) []dockerMount {
	if len(vols) > 0 {
		out := make([]dockerMount, 0, len(vols))
		for _, v := range vols {
			var target string
			switch {
			case strings.HasSuffix(v, "-agent"):
				target = "/app/agent"
			case strings.HasSuffix(v, "-local"):
				target = "/app/.local"
			case strings.HasSuffix(v, "-castlet"):
				target = "/app/.castlet"
			default:
				continue
			}
			out = append(out, dockerMount{
				Type:   "volume",
				Source: v,
				Target: target,
			})
		}
		if len(out) > 0 {
			return out
		}
	}
	var out []dockerMount
	for _, m := range existing {
		if m.Type != "volume" || m.Name == "" || m.Destination == "" {
			continue
		}
		out = append(out, dockerMount{
			Type:     "volume",
			Source:   m.Name,
			Target:   m.Destination,
			ReadOnly: !m.RW,
		})
	}
	return out
}

// Delete removes the container and its tracked named volumes. A missing container is success.
func (d *DockerHost) Delete(ctx context.Context, id string) error {
	if strings.TrimSpace(id) == "" || id == "pending" {
		return errors.New("missing machine id")
	}
	mu := d.containerLock(id)
	mu.Lock()
	defer mu.Unlock()
	var vols []string
	if info, err := d.api.containerInspect(ctx, id); err == nil {
		vols = parseVolumesLabel(info.Config.Labels)
	} else if !errors.Is(err, ErrNotFound) {
		vols = d.trackedVolumes(id)
	} else {
		vols = d.trackedVolumes(id)
	}

	err := d.api.containerRemove(ctx, id, true)
	d.forget(id)
	d.untrack(id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}

	var firstErr error
	for _, vol := range vols {
		if vol == "" {
			continue
		}
		if verr := d.api.volumeRemove(ctx, vol); verr != nil && !errors.Is(verr, ErrNotFound) {
			if firstErr == nil {
				firstErr = verr
			}
		}
	}
	return firstErr
}

// List returns all containers managed by castbot.
func (d *DockerHost) List(ctx context.Context) ([]Machine, error) {
	items, err := d.api.containerList(ctx, []string{labelManaged + "=true"})
	if err != nil {
		return nil, err
	}
	out := make([]Machine, 0, len(items))
	for _, item := range items {
		if item.Labels[labelManaged] != "true" {
			continue
		}
		m := machineFromSummary(item)
		d.syncObserved(m, parseIdleLabel(item.Labels), parseVolumesLabel(item.Labels))
		out = append(out, m)
	}
	return out, nil
}

// CachedStatus returns a recent Status result from memory without calling Docker.
func (d *DockerHost) CachedStatus(id string) (Machine, bool) {
	return d.cachedFor(id, statusWarm)
}

// ForgetStatus evicts a cached Status entry so the next Status calls Docker.
func (d *DockerHost) ForgetStatus(id string) {
	d.forget(id)
}

func (d *DockerHost) cached(id string) (Machine, bool) {
	return d.cachedFor(id, statusReuse)
}

func (d *DockerHost) cachedFor(id string, max time.Duration) (Machine, bool) {
	now := d.now()
	d.statusMu.Lock()
	defer d.statusMu.Unlock()
	hit, ok := d.cache[id]
	if !ok || now.Sub(hit.at) >= max {
		return Machine{}, false
	}
	return hit.vm, true
}

func (d *DockerHost) remember(vm Machine) {
	if vm.ID == "" {
		return
	}
	now := d.now()
	d.statusMu.Lock()
	defer d.statusMu.Unlock()
	if d.cache == nil {
		d.cache = map[string]statusHit{}
	}
	d.cache[vm.ID] = statusHit{at: now, vm: vm}
}

func (d *DockerHost) forget(id string) {
	d.statusMu.Lock()
	delete(d.cache, id)
	d.statusMu.Unlock()
}

// ShareGuestRead makes agent-owned files in the archive trees group-readable
// inside the container using docker exec as root.
func (d *DockerHost) ShareGuestRead(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" || id == "pending" || strings.Contains(id, "/") {
		return errors.New("share read")
	}
	execID, err := d.api.execCreate(ctx, id, "0", shareReadArgv)
	if err != nil {
		return errors.New("share read")
	}
	if err := d.api.execStart(ctx, execID); err != nil {
		return errors.New("share read")
	}
	inspect, err := d.api.execInspect(ctx, execID)
	if err != nil || inspect.Running || inspect.ExitCode != 0 {
		return errors.New("share read")
	}
	return nil
}

// Probe polls /castlet/health on the loopback endpoint.
func (d *DockerHost) Probe(ctx context.Context, endpoint, agentToken string) error {
	return d.castlet().Probe(ctx, endpoint, agentToken)
}

// Stream opens message/send on the loopback endpoint and keeps the container
// pinned active until the returned stream is closed.
func (d *DockerHost) Stream(ctx context.Context, endpoint, agentToken string, req runtime.Send) (runtime.Stream, error) {
	release := d.beginStream(endpoint)
	st, err := d.castlet().Stream(ctx, endpoint, agentToken, req)
	if err != nil {
		release()
		return nil, err
	}
	return &trackedStream{Stream: st, done: release}, nil
}

// Approve posts permission/respond to the guest.
func (d *DockerHost) Approve(ctx context.Context, endpoint, agentToken, requestID string, allow bool) error {
	d.touchEndpoint(endpoint)
	return d.castlet().Approve(ctx, endpoint, agentToken, requestID, allow)
}

// Cancel posts task/cancel to the guest.
func (d *DockerHost) Cancel(ctx context.Context, endpoint, agentToken, streamID string) error {
	d.touchEndpoint(endpoint)
	return d.castlet().Cancel(ctx, endpoint, agentToken, streamID)
}

// PutFile writes one workspace file to the guest.
func (d *DockerHost) PutFile(ctx context.Context, endpoint, agentToken, name string, body io.Reader) error {
	d.touchEndpoint(endpoint)
	return d.castlet().PutFile(ctx, endpoint, agentToken, name, body)
}

// GetFile reads one workspace file from the guest.
func (d *DockerHost) GetFile(ctx context.Context, endpoint, agentToken, name string) (io.ReadCloser, error) {
	d.touchEndpoint(endpoint)
	return d.castlet().GetFile(ctx, endpoint, agentToken, name)
}

// Reload posts /castlet/reload to the guest.
func (d *DockerHost) Reload(ctx context.Context, endpoint, agentToken string) error {
	d.touchEndpoint(endpoint)
	return d.castlet().Reload(ctx, endpoint, agentToken)
}

// PushCLI posts the CLI token hash set to the guest.
func (d *DockerHost) PushCLI(ctx context.Context, endpoint, agentToken string, body []byte) error {
	d.touchEndpoint(endpoint)
	return d.castlet().PushCLI(ctx, endpoint, agentToken, body)
}

// PullJournal reads journal entries after a sequence number from the guest.
func (d *DockerHost) PullJournal(ctx context.Context, endpoint, agentToken string, after int) ([]byte, error) {
	d.touchEndpoint(endpoint)
	return d.castlet().PullJournal(ctx, endpoint, agentToken, after)
}

// Health reads /castlet/health on the guest.
func (d *DockerHost) Health(ctx context.Context, endpoint, agentToken string) (string, error) {
	return d.castlet().Health(ctx, endpoint, agentToken)
}

// ExportMemory streams GET /castlet/memory from the guest.
func (d *DockerHost) ExportMemory(ctx context.Context, endpoint, agentToken string) (io.ReadCloser, error) {
	d.touchEndpoint(endpoint)
	return d.castlet().ExportMemory(ctx, endpoint, agentToken)
}

// ImportMemory streams PUT /castlet/memory to the guest.
func (d *DockerHost) ImportMemory(ctx context.Context, endpoint, agentToken string, body io.Reader) error {
	d.touchEndpoint(endpoint)
	return d.castlet().ImportMemory(ctx, endpoint, agentToken, body)
}

// ListWorkspace reads GET /castlet/files from the guest.
func (d *DockerHost) ListWorkspace(ctx context.Context, endpoint, agentToken string) ([]WorkspaceFile, error) {
	d.touchEndpoint(endpoint)
	return d.castlet().ListWorkspace(ctx, endpoint, agentToken)
}

// ReadWorkspace streams GET /castlet/files/<name> from the guest.
func (d *DockerHost) ReadWorkspace(ctx context.Context, endpoint, agentToken, name string) (io.ReadCloser, error) {
	d.touchEndpoint(endpoint)
	return d.castlet().ReadWorkspace(ctx, endpoint, agentToken, name)
}

// WriteWorkspace streams PUT /castlet/files/<name> to the guest.
func (d *DockerHost) WriteWorkspace(ctx context.Context, endpoint, agentToken, name string, body io.Reader) error {
	d.touchEndpoint(endpoint)
	return d.castlet().WriteWorkspace(ctx, endpoint, agentToken, name, body)
}

// Logs reads GET /castlet/logs from the guest.
func (d *DockerHost) Logs(ctx context.Context, endpoint, agentToken string) (string, error) {
	return d.castlet().Logs(ctx, endpoint, agentToken)
}

// DialDesktop opens the computer socket on the guest and pins the container
// active until the returned connection is closed.
func (d *DockerHost) DialDesktop(ctx context.Context, endpoint, agentToken string) (net.Conn, error) {
	release := d.beginDesktop(endpoint)
	conn, err := d.castlet().DialDesktop(ctx, endpoint, agentToken)
	if err != nil {
		release()
		return nil, err
	}
	return &trackedConn{Conn: conn, done: release}, nil
}

// HoldDesktop sets or clears the person's desktop hold on the guest and updates
// idle tracking so a held desktop is never auto-paused.
func (d *DockerHost) HoldDesktop(ctx context.Context, endpoint, agentToken string, held bool) error {
	d.touchEndpoint(endpoint)
	if err := d.castlet().HoldDesktop(ctx, endpoint, agentToken, held); err != nil {
		return err
	}
	d.setDesktopHeld(endpoint, held)
	return nil
}

// ExportState streams GET /castlet/archive from the guest.
func (d *DockerHost) ExportState(ctx context.Context, endpoint, agentToken string) (io.ReadCloser, error) {
	d.touchEndpoint(endpoint)
	return d.castlet().ExportState(ctx, endpoint, agentToken)
}

// ImportState streams PUT /castlet/archive to the guest.
func (d *DockerHost) ImportState(ctx context.Context, endpoint, agentToken string, body io.Reader, limit int64) (StateReceipt, error) {
	d.touchEndpoint(endpoint)
	return d.castlet().ImportState(ctx, endpoint, agentToken, body, limit)
}

// ExportArchive streams GET /castlet/archive from the guest.
func (d *DockerHost) ExportArchive(ctx context.Context, endpoint, agentToken string) (io.ReadCloser, bool, error) {
	d.touchEndpoint(endpoint)
	return d.castlet().ExportArchive(ctx, endpoint, agentToken)
}

// PutArchive streams one piece of PUT /castlet/archive to the guest.
func (d *DockerHost) PutArchive(ctx context.Context, endpoint, agentToken string, body io.Reader, limit int64, final bool) (StateReceipt, error) {
	d.touchEndpoint(endpoint)
	return d.castlet().PutArchive(ctx, endpoint, agentToken, body, limit, final)
}

type trackedStream struct {
	runtime.Stream
	once sync.Once
	done func()
}

func (s *trackedStream) Close() error {
	err := s.Stream.Close()
	s.once.Do(s.done)
	return err
}

type trackedConn struct {
	net.Conn
	once sync.Once
	done func()
}

func (c *trackedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.done)
	return err
}

func normalizeEndpoint(endpoint string) string {
	return strings.TrimRight(strings.TrimSpace(endpoint), "/")
}

func (d *DockerHost) trackRunning(id, endpoint string, idle time.Duration, vols []string) {
	if id == "" {
		return
	}
	if idle <= 0 {
		idle = DefaultIdle
	}
	now := d.now()
	norm := normalizeEndpoint(endpoint)

	d.actMu.Lock()
	defer d.actMu.Unlock()
	entry, ok := d.activity[id]
	if !ok {
		entry = &containerActivity{id: id}
		d.activity[id] = entry
	}
	if entry.endpoint != "" && entry.endpoint != norm && d.byEndpoint[entry.endpoint] == id {
		delete(d.byEndpoint, entry.endpoint)
	}
	entry.endpoint = norm
	entry.idle = idle
	entry.lastActive = now
	entry.running = true
	entry.activeStreams = 0
	entry.activeDesktops = 0
	entry.desktopHeld = false
	if len(vols) > 0 {
		entry.volumes = append([]string(nil), vols...)
	}
	if norm != "" {
		d.byEndpoint[norm] = id
	}
}

func (d *DockerHost) syncObserved(m Machine, idle time.Duration, vols []string) {
	if m.ID == "" {
		return
	}
	if idle <= 0 {
		idle = DefaultIdle
	}
	now := d.now()
	norm := normalizeEndpoint(m.Endpoint)

	d.actMu.Lock()
	defer d.actMu.Unlock()
	entry, ok := d.activity[m.ID]
	if !ok {
		if m.State != "running" {
			return
		}
		entry = &containerActivity{
			id:         m.ID,
			endpoint:   norm,
			idle:       idle,
			lastActive: now,
			running:    true,
			volumes:    append([]string(nil), vols...),
		}
		d.activity[m.ID] = entry
		if norm != "" {
			d.byEndpoint[norm] = m.ID
		}
		return
	}
	if len(vols) > 0 {
		entry.volumes = append([]string(nil), vols...)
	}
	if m.State == "running" {
		if !entry.running {
			entry.lastActive = now
		}
		entry.running = true
		if norm != "" && norm != entry.endpoint {
			if entry.endpoint != "" && d.byEndpoint[entry.endpoint] == m.ID {
				delete(d.byEndpoint, entry.endpoint)
			}
			entry.endpoint = norm
			d.byEndpoint[norm] = m.ID
		}
	} else {
		entry.running = false
		entry.desktopHeld = false
		if entry.endpoint != "" && d.byEndpoint[entry.endpoint] == m.ID {
			delete(d.byEndpoint, entry.endpoint)
		}
		entry.endpoint = ""
	}
}

func (d *DockerHost) markPaused(id string) {
	d.actMu.Lock()
	defer d.actMu.Unlock()
	entry, ok := d.activity[id]
	if !ok {
		return
	}
	entry.running = false
	entry.desktopHeld = false
	if entry.endpoint != "" && d.byEndpoint[entry.endpoint] == id {
		delete(d.byEndpoint, entry.endpoint)
	}
	entry.endpoint = ""
}

func (d *DockerHost) untrack(id string) {
	d.actMu.Lock()
	defer d.actMu.Unlock()
	entry, ok := d.activity[id]
	if !ok {
		return
	}
	if entry.endpoint != "" && d.byEndpoint[entry.endpoint] == id {
		delete(d.byEndpoint, entry.endpoint)
	}
	delete(d.activity, id)
}

func (d *DockerHost) trackedVolumes(id string) []string {
	d.actMu.Lock()
	defer d.actMu.Unlock()
	entry, ok := d.activity[id]
	if !ok {
		return nil
	}
	return append([]string(nil), entry.volumes...)
}

func (d *DockerHost) touchEndpoint(endpoint string) {
	norm := normalizeEndpoint(endpoint)
	if norm == "" {
		return
	}
	now := d.now()
	d.actMu.Lock()
	defer d.actMu.Unlock()
	id, ok := d.byEndpoint[norm]
	if !ok {
		return
	}
	if entry, ok := d.activity[id]; ok {
		entry.lastActive = now
	}
}

func (d *DockerHost) beginStream(endpoint string) func() {
	norm := normalizeEndpoint(endpoint)
	if norm == "" {
		return func() {}
	}
	now := d.now()
	d.actMu.Lock()
	id, ok := d.byEndpoint[norm]
	if !ok {
		d.actMu.Unlock()
		return func() {}
	}
	entry, ok := d.activity[id]
	if !ok {
		d.actMu.Unlock()
		return func() {}
	}
	entry.lastActive = now
	entry.activeStreams++
	d.actMu.Unlock()

	return func() {
		doneAt := d.now()
		d.actMu.Lock()
		defer d.actMu.Unlock()
		if e, ok := d.activity[id]; ok {
			if e.activeStreams > 0 {
				e.activeStreams--
			}
			e.lastActive = doneAt
		}
	}
}

func (d *DockerHost) beginDesktop(endpoint string) func() {
	norm := normalizeEndpoint(endpoint)
	if norm == "" {
		return func() {}
	}
	now := d.now()
	d.actMu.Lock()
	id, ok := d.byEndpoint[norm]
	if !ok {
		d.actMu.Unlock()
		return func() {}
	}
	entry, ok := d.activity[id]
	if !ok {
		d.actMu.Unlock()
		return func() {}
	}
	entry.lastActive = now
	entry.activeDesktops++
	d.actMu.Unlock()

	return func() {
		doneAt := d.now()
		d.actMu.Lock()
		defer d.actMu.Unlock()
		if e, ok := d.activity[id]; ok {
			if e.activeDesktops > 0 {
				e.activeDesktops--
			}
			e.lastActive = doneAt
		}
	}
}

func (d *DockerHost) setDesktopHeld(endpoint string, held bool) {
	norm := normalizeEndpoint(endpoint)
	if norm == "" {
		return
	}
	now := d.now()
	d.actMu.Lock()
	defer d.actMu.Unlock()
	id, ok := d.byEndpoint[norm]
	if !ok {
		return
	}
	if entry, ok := d.activity[id]; ok {
		entry.desktopHeld = held
		entry.lastActive = now
	}
}

func (d *DockerHost) sweepLoop(ctx context.Context, interval time.Duration) {
	defer d.wg.Done()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.sweepIdle(ctx)
		}
	}
}

func (d *DockerHost) sweepIdle(ctx context.Context) {
	now := d.now()
	d.actMu.Lock()
	var due []string
	for id, entry := range d.activity {
		if entry.isIdleAt(now) {
			due = append(due, id)
		}
	}
	d.actMu.Unlock()

	if len(due) == 0 {
		return
	}
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, id := range due {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(containerID string) {
			defer wg.Done()
			defer func() { <-sem }()
			mu := d.containerLock(containerID)
			mu.Lock()
			defer mu.Unlock()
			checkNow := d.now()
			d.actMu.Lock()
			entry, ok := d.activity[containerID]
			stillIdle := ok && entry.isIdleAt(checkNow)
			d.actMu.Unlock()
			if !stillIdle {
				return
			}
			pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			_, _ = d.pauseLocked(pctx, containerID)
			cancel()
		}(id)
	}
	wg.Wait()
}

func (e *containerActivity) isIdleAt(now time.Time) bool {
	if e == nil || !e.running || e.idle <= 0 {
		return false
	}
	if e.activeStreams > 0 || e.activeDesktops > 0 || e.desktopHeld {
		return false
	}
	return now.Sub(e.lastActive) >= e.idle
}

func validateDockerSpec(spec CreateSpec) error {
	if spec.Name == "" || spec.AgentID == "" || spec.Image == "" || spec.Bootstrap == "" {
		return errors.New("machine spec is incomplete")
	}
	if strings.ContainsAny(spec.Name, " /") || spec.Name != strings.ToLower(spec.Name) {
		return errors.New("machine name is invalid")
	}
	u, err := url.Parse(spec.ControlURL)
	if err != nil || u.Host == "" || (!strings.EqualFold(u.Scheme, "https") && !strings.EqualFold(u.Scheme, "http")) {
		return errors.New("control plane URL is invalid")
	}
	return nil
}

func volumeInstanceID(agentID string) (string, error) {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(agentID)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-', r == '_':
			b.WriteByte('-')
		}
		if b.Len() >= 24 {
			break
		}
	}
	prefix := strings.Trim(b.String(), "-")
	if prefix == "" {
		prefix = "agent"
	}
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + "-" + hex.EncodeToString(buf), nil
}

func machineFromInspect(info dockerContainerInspect, httpPort int) Machine {
	if httpPort <= 0 {
		httpPort = DefaultHTTPPort
	}
	state, failure := mapDockerState(info.State)
	name := strings.TrimSpace(info.Config.Labels[labelName])
	if name == "" {
		name = strings.TrimPrefix(strings.TrimSpace(info.Name), "/")
	}
	ep := ""
	rejected := false
	if state == "running" {
		ep, rejected = inspectLoopbackEndpoint(info.NetworkSettings.Ports, httpPort)
	}
	return Machine{
		ID:              info.ID,
		Name:            name,
		State:           state,
		Failure:         failure,
		Endpoint:        ep,
		AddressRejected: rejected,
		Image:           info.Config.Image,
		Region:          "Docker",
		CPU:             parseIntLabel(info.Config.Labels, labelCPU, DefaultCPU),
		Memory:          parseIntLabel(info.Config.Labels, labelMemoryMiB, DefaultMemoryMiB),
		Tags:            parseTagsLabel(info.Config.Labels),
	}
}

func machineFromSummary(item dockerContainerSummary) Machine {
	state := mapDockerSummaryState(item.State)
	name := strings.TrimSpace(item.Labels[labelName])
	if name == "" && len(item.Names) > 0 {
		name = strings.TrimPrefix(strings.TrimSpace(item.Names[0]), "/")
	}
	ep := ""
	if state == "running" {
		ep = summaryLoopbackEndpoint(item.Ports, DefaultHTTPPort)
	}
	return Machine{
		ID:       item.ID,
		Name:     name,
		State:    state,
		Endpoint: ep,
		Image:    item.Image,
		Region:   "Docker",
		CPU:      parseIntLabel(item.Labels, labelCPU, DefaultCPU),
		Memory:   parseIntLabel(item.Labels, labelMemoryMiB, DefaultMemoryMiB),
		Tags:     parseTagsLabel(item.Labels),
	}
}

func mapDockerState(s dockerContainerState) (state, failure string) {
	status := strings.ToLower(strings.TrimSpace(s.Status))
	switch {
	case status == "running" || (s.Running && !s.Paused):
		return "running", ""
	case status == "paused" || s.Paused:
		return "paused", ""
	case status == "created":
		return "paused", ""
	case status == "restarting":
		return "creating", ""
	case status == "dead" || status == "removing" || s.Dead:
		return "terminated", s.Error
	case status == "exited":
		if s.OOMKilled {
			return "failed", "out of memory"
		}
		if strings.TrimSpace(s.Error) != "" {
			return "failed", strings.TrimSpace(s.Error)
		}
		if s.ExitCode == 0 || s.ExitCode == 137 || s.ExitCode == 143 {
			return "paused", ""
		}
		return "failed", fmt.Sprintf("exited with code %d", s.ExitCode)
	default:
		if s.Error != "" {
			return "failed", s.Error
		}
		return "paused", ""
	}
}

func mapDockerSummaryState(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "running":
		return "running"
	case "paused", "exited", "created":
		return "paused"
	case "restarting":
		return "creating"
	case "dead", "removing":
		return "terminated"
	default:
		return "paused"
	}
}

func inspectLoopbackEndpoint(ports map[string][]dockerPortBinding, httpPort int) (endpoint string, rejected bool) {
	key := fmt.Sprintf("%d/tcp", httpPort)
	bindings := ports[key]
	if len(bindings) == 0 {
		return "", false
	}
	sawBinding := false
	for _, b := range bindings {
		port := strings.TrimSpace(b.HostPort)
		if port == "" {
			continue
		}
		sawBinding = true
		ip := strings.TrimSpace(b.HostIP)
		var candidate string
		switch strings.ToLower(ip) {
		case "127.0.0.1", "localhost":
			candidate = "http://" + strings.ToLower(ip) + ":" + port
		case "::1":
			candidate = "http://[::1]:" + port
		default:
			continue
		}
		if validateLoopbackEdge(candidate) == nil {
			return candidate, false
		}
	}
	return "", sawBinding
}

func summaryLoopbackEndpoint(ports []dockerSummaryPort, httpPort int) string {
	for _, p := range ports {
		if p.PrivatePort != httpPort || p.Type != "tcp" || p.PublicPort <= 0 {
			continue
		}
		ip := strings.TrimSpace(p.IP)
		var candidate string
		switch strings.ToLower(ip) {
		case "127.0.0.1", "localhost":
			candidate = fmt.Sprintf("http://%s:%d", strings.ToLower(ip), p.PublicPort)
		case "::1":
			candidate = fmt.Sprintf("http://[::1]:%d", p.PublicPort)
		default:
			continue
		}
		if validateLoopbackEdge(candidate) == nil {
			return candidate
		}
	}
	return ""
}

func parseTagsLabel(labels map[string]string) []string {
	raw := strings.TrimSpace(labels[labelTags])
	if raw == "" {
		return nil
	}
	if strings.HasPrefix(raw, "[") {
		var tags []string
		if json.Unmarshal([]byte(raw), &tags) == nil {
			return tags
		}
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseVolumesLabel(labels map[string]string) []string {
	raw := strings.TrimSpace(labels[labelVolumes])
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseIdleLabel(labels map[string]string) time.Duration {
	raw := strings.TrimSpace(labels[labelIdleSeconds])
	if raw == "" {
		return DefaultIdle
	}
	sec, err := strconv.Atoi(raw)
	if err != nil || sec <= 0 {
		return DefaultIdle
	}
	return time.Duration(sec) * time.Second
}

func parseIntLabel(labels map[string]string, key string, fallback int) int {
	raw := strings.TrimSpace(labels[key])
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return fallback
	}
	return n
}
