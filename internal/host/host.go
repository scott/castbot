// Package host starts agent machines.
// The MicroVM implementation talks to the machine API.
// The Docker helper in this package is local only and never calls that API.
package host

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"time"

	"github.com/scott/castbot/internal/runtime"
)

const (
	// DefaultIdle is the auto-pause idle time when an agent has none saved.
	DefaultIdle = 5 * time.Minute
	// DefaultCPU and DefaultMemoryMiB are the small machine. Medium is
	// 2 vCPU and 4 GiB. Large is 8 vCPU and 16 GiB. A computer needs large.
	// A MicroVM cannot change size in place. A larger size is a new machine.
	DefaultCPU       = 1
	DefaultMemoryMiB = 2048
	// DefaultDisk is the disk on that size. An archive copy stops there.
	DefaultDisk     = 50 << 30
	DefaultHTTPPort = 8080
	DefaultRegion   = "mkc1"
)

var (
	// ErrFailed means the machine reached a failed state and was deleted.
	ErrFailed = errors.New("machine failed")
	// ErrName means the typed name did not match the agent.
	ErrName = errors.New("name does not match")
	// ErrCancel means task/cancel was not accepted. The machine stays up.
	ErrCancel = errors.New("the runtime cannot cancel a turn yet")
	// ErrNotSupported is returned for a call this host cannot make.
	ErrNotSupported = errors.New("not supported")
	// ErrNoArchive means the guest has no archive export or import.
	ErrNoArchive = errors.New("guest has no archive")
	// ErrArchiveTooBig means the archive is larger than the destination disk.
	ErrArchiveTooBig = errors.New("archive is too big")
	// ErrNoRequest means the agent has no matching permission prompt.
	ErrNoRequest = errors.New("no pending permission request")
)

// Failed is a create that reached a failed state. The machine was deleted.
type Failed struct {
	Reason string
}

func (e *Failed) Error() string {
	if e == nil || e.Reason == "" {
		return ErrFailed.Error()
	}
	return ErrFailed.Error() + ": " + e.Reason
}

func (e *Failed) Unwrap() error { return ErrFailed }

// CreateSpec is one machine. Env on the wire is only the control plane
// URL, the agent id, and a one-time bootstrap token.
type CreateSpec struct {
	Name            string
	AgentID         string
	Image           string
	Region          string
	CPU             int
	MemoryMiB       int
	CPUUnlimited    bool
	MemoryUnlimited bool
	Idle            time.Duration
	HTTPPort        int
	ControlURL      string
	Bootstrap       string
	// Tags are added after castbot and agent:<id>. The server adds
	// castbot-inst:<id>. The live harness sets castbot-live.
	Tags []string
	// Accepted runs after the machine API accepts the create and before
	// the client polls for running. It may be nil. The machine id is set.
	Accepted func(Machine)
}

// InstanceTag is the tag that ties a machine to one database.
// The orphan sweep deletes only machines that carry this exact tag.
func InstanceTag(id string) string {
	return "castbot-inst:" + strings.TrimSpace(id)
}

// Machine is the record returned by the machine API.
// Endpoint is the edge base URL. It is empty until the API publishes a hostname.
// AddressRejected is set only when a published hostname fails the https and
// .microvm.ondigitalocean.com check. An empty Endpoint with AddressRejected
// false means the hostname was not published yet.
type Machine struct {
	ID              string
	Name            string
	State           string
	Failure         string
	Endpoint        string
	AddressRejected bool
	Image           string
	Region          string
	CPU             int
	Memory          int
	Tags            []string
}

// AgentHost is the control plane's view of one agent machine.
// Status reads the machine API only. It must not call the guest.
type AgentHost interface {
	Create(ctx context.Context, spec CreateSpec) (Machine, error)
	Status(ctx context.Context, id string) (Machine, error)
	Wake(ctx context.Context, id string) (Machine, error)
	Pause(ctx context.Context, id string) (Machine, error)
	Delete(ctx context.Context, id string) error
	Probe(ctx context.Context, endpoint, agentToken string) error
	Stream(ctx context.Context, endpoint, agentToken string, req runtime.Send) (runtime.Stream, error)
	Approve(ctx context.Context, endpoint, agentToken, requestID string, allow bool) error
	Cancel(ctx context.Context, endpoint, agentToken, streamID string) error
	PutFile(ctx context.Context, endpoint, agentToken, name string, body io.Reader) error
	GetFile(ctx context.Context, endpoint, agentToken, name string) (io.ReadCloser, error)
	Reload(ctx context.Context, endpoint, agentToken string) error
	// PushCLI sends the CLI token hash set to a running guest. It does not wake a paused machine.
	PushCLI(ctx context.Context, endpoint, agentToken string, body []byte) error
	// PullJournal reads journal entries after a sequence number from a running guest.
	PullJournal(ctx context.Context, endpoint, agentToken string, after int) ([]byte, error)
	// Health reads /castlet/health. The version is the guest bundle version.
	// A hard failure is ErrGuest. A boot that is still coming up is ErrGuestWait.
	Health(ctx context.Context, endpoint, agentToken string) (version string, err error)
	// ExportMemory and ImportMemory stream the memory tar. The caller's context
	// is the deadline. These do not use the short edge client.
	ExportMemory(ctx context.Context, endpoint, agentToken string) (io.ReadCloser, error)
	ImportMemory(ctx context.Context, endpoint, agentToken string, body io.Reader) error
	// ListWorkspace, ReadWorkspace, and WriteWorkspace move workspace files.
	ListWorkspace(ctx context.Context, endpoint, agentToken string) ([]WorkspaceFile, error)
	ReadWorkspace(ctx context.Context, endpoint, agentToken, name string) (io.ReadCloser, error)
	WriteWorkspace(ctx context.Context, endpoint, agentToken, name string, body io.Reader) error
	// Logs reads the guest log tail. A request to a paused guest wakes it,
	// so callers must skip Logs unless the saved state is already running.
	Logs(ctx context.Context, endpoint, agentToken string) (string, error)
	// DialDesktop opens the guest computer socket. The caller splices frames.
	// The returned conn is already past the websocket handshake.
	DialDesktop(ctx context.Context, endpoint, agentToken string) (net.Conn, error)
	// HoldDesktop sets or clears the person's lock. It does not open a second socket.
	HoldDesktop(ctx context.Context, endpoint, agentToken string, held bool) error
}

// WorkspaceFile is one guest workspace path and its size. It has no contents.
type WorkspaceFile struct {
	Name string
	Size int64
}

// StateReceipt is the new guest's report of one archive import.
type StateReceipt struct {
	Sum    [32]byte
	Files  int
	Memory int64
	Bytes  int64
}

// StateCopier moves one guest archive. Hosts that do not implement it keep
// the per-file copy. ErrNoArchive means this guest has no archive endpoint.
type StateCopier interface {
	ExportState(ctx context.Context, endpoint, agentToken string) (io.ReadCloser, error)
	ImportState(ctx context.Context, endpoint, agentToken string, body io.Reader, limit int64) (StateReceipt, error)
}

// ErrNoMemoryFiles means this guest image predates the per-file memory API.
var ErrNoMemoryFiles = errors.New("memory file endpoint unavailable")

// MemoryFileHost reads, writes, and deletes individual files under memory/.
// Callers fall back to ExportMemory and ImportMemory when a host does not
// implement it or a guest returns ErrNoMemoryFiles.
type MemoryFileHost interface {
	ListMemoryFiles(ctx context.Context, endpoint, agentToken string) ([]WorkspaceFile, error)
	ReadMemoryFile(ctx context.Context, endpoint, agentToken, name string) (io.ReadCloser, error)
	WriteMemoryFile(ctx context.Context, endpoint, agentToken, name string, body io.Reader) error
	DeleteMemoryFile(ctx context.Context, endpoint, agentToken, name string) error
}

// PartialCopier is a guest that can import an archive in more than one
// request. ExportArchive reports whether directory modes can wait for the
// last piece. PutArchive sends one piece. final is false while a later
// piece may add files inside directories from this piece.
type PartialCopier interface {
	ExportArchive(ctx context.Context, endpoint, agentToken string) (io.ReadCloser, bool, error)
	PutArchive(ctx context.Context, endpoint, agentToken string, body io.Reader, limit int64, final bool) (StateReceipt, error)
}

// GuestSharer makes agent-owned files in the archive trees group-readable
// on one machine. Replace calls it once after a copy could not read a file.
// The call does not print file contents.
type GuestSharer interface {
	ShareGuestRead(ctx context.Context, id string) error
}

// HostInfo describes host-level display metadata and capabilities for the UI.
type HostInfo struct {
	Kind             string
	RegionLabel      string
	ShowPricing      bool
	FlexibleSizing   bool
	CanResizeInPlace bool
	HostCPU          int
	HostMemoryMiB    int
	PauseMode        string
}

// MetaProvider is an optional interface for hosts that report their kind,
// region label, pricing visibility, and host capabilities.
type MetaProvider interface {
	HostMeta() HostInfo
}

// Resizer is an optional interface for hosts that can update CPU and memory
// limits on an existing machine without creating a full archive replacement.
// A zero cpu or memoryMiB removes that limit (shared host resources).
type Resizer interface {
	Resize(ctx context.Context, id string, cpu, memoryMiB int) (Machine, error)
}

// Unreadable is one archive path the guest could not read.
// Path is a relative archive name such as memory/notes.md. It has no contents.
type Unreadable struct {
	Path string
}

func (e *Unreadable) Error() string {
	if e == nil || e.Path == "" {
		return "unreadable"
	}
	return "unreadable " + e.Path
}

var (
	// ErrGuest is a hard guest failure. Replace does not retry it.
	ErrGuest = errors.New("guest failed")
	// ErrGuestWait means the guest is not ready yet.
	ErrGuestWait = errors.New("guest is not ready")
)

// ConfirmName accepts a delete only when the typed text is the agent name.
func ConfirmName(typed, name string) error {
	name = strings.TrimSpace(name)
	if name == "" || strings.TrimSpace(typed) != name {
		return ErrName
	}
	return nil
}

// ReplaceTag marks a machine created for one replacement.
func ReplaceTag(id string) string {
	return "castbot-replace:" + strings.TrimSpace(id)
}

// MachineName is the DigitalOcean machine API name for one agent.
// It is castbot-{slug}-{short id}, lowercase, within the 63-character limit.
func MachineName(agentName, agentID string) string {
	base := machineNameSlug(agentName)
	if base == "" {
		base = "agent"
	}
	suffix := machineNameSuffix(agentID)
	name := "castbot-" + base + "-" + suffix
	if len(name) > 63 {
		maxBase := 63 - len("castbot--") - len(suffix)
		if maxBase < 1 {
			maxBase = 1
		}
		base = strings.Trim(base[:maxBase], "-")
		if base == "" {
			base = "agent"
		}
		name = "castbot-" + base + "-" + suffix
	}
	return strings.TrimRight(name, "-")
}

func machineNameSlug(name string) string {
	var b strings.Builder
	prevHyphen := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
			prevHyphen = false
		case r == '\'' || r == '\u2019':
		default:
			if b.Len() > 0 && !prevHyphen {
				b.WriteByte('-')
				prevHyphen = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 48 {
		out = strings.Trim(out[:48], "-")
	}
	return out
}

func machineNameSuffix(agentID string) string {
	id := strings.ToLower(strings.TrimSpace(agentID))
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// LiveLeftovers returns castbot-live machines this process may delete.
// Demo names and the castbot-s00 tag stay out even if they also carry the tag.
func LiveLeftovers(vms []Machine) []Machine {
	var out []Machine
	for _, vm := range vms {
		tagged := false
		for _, tag := range vm.Tags {
			if tag == "castbot-live" {
				tagged = true
			}
		}
		if !tagged {
			continue
		}
		if err := GuardDelete(vm); err != nil {
			continue
		}
		out = append(out, vm)
	}
	return out
}

// LiveWindow reports whether a live test has enough time to create a machine
// and still delete it if the run is slow. go test's default timeout is 10
// minutes, which is not enough, and a timeout panic skips cleanup.
func LiveWindow(deadline time.Time, hasDeadline bool, now time.Time) error {
	if !hasDeadline || deadline.Sub(now) < 40*time.Minute {
		return errors.New("live test needs go test -tags live -timeout 45m")
	}
	return nil
}

// GuardDelete refuses the two demo machines and the leftover probe tag.
// The live harness calls it before a delete. Product deletes of machines
// this process created do not need it, because those rows are not the demos.
func GuardDelete(m Machine) error {
	if strings.HasPrefix(m.Name, "cast-demo-agent") {
		return errors.New("refusing to delete a demo machine")
	}
	for _, tag := range m.Tags {
		if tag == "castbot-s00" {
			return errors.New("refusing to delete a probe machine")
		}
	}
	return nil
}
