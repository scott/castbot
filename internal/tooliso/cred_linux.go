//go:build linux

package tooliso

import (
	"errors"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"syscall"
)

// RuntimeUser is the account that runs the Cast runtime.
const RuntimeUser = "nobody"

// CastletUser is the dedicated account that runs the castlet supervisor,
// separated from RuntimeUser so the runtime cannot read /app/.castlet,
// tamper with /app/.cast, signal castlet, or pass sameUserPeer checks.
const CastletUser = "castlet"

// DesktopUser is the isolated account that runs the desktop session.
const DesktopUser = "desktop"

// SealGroup is the group granting RuntimeUser read-only access to /app/.cast.
const SealGroup = "castseal"

// WorkGroup is the shared workspace group for /app/agent.
const WorkGroup = "castwork"

func lookupGroupID(name string) (uint32, bool) {
	g, err := user.LookupGroup(name)
	if err != nil {
		return 0, false
	}
	gid, err := strconv.Atoi(g.Gid)
	if err != nil || gid < 0 {
		return 0, false
	}
	return uint32(gid), true
}

func appendGroup(groups []uint32, gid uint32) []uint32 {
	for _, g := range groups {
		if g == gid {
			return groups
		}
	}
	return append(groups, gid)
}

func runtimeCredential() (*syscall.Credential, error) {
	cred, err := credential(RuntimeUser)
	if err != nil {
		return nil, err
	}
	if sealGID, ok := lookupGroupID(SealGroup); ok {
		cred.Groups = appendGroup(cred.Groups, sealGID)
	}
	return cred, nil
}

func castletCredential() (*syscall.Credential, error) {
	if cred, err := credential(CastletUser); err == nil {
		if workGID, ok := lookupGroupID(WorkGroup); ok {
			cred.Groups = appendGroup(cred.Groups, workGID)
		}
		if sealGID, ok := lookupGroupID(SealGroup); ok {
			cred.Groups = appendGroup(cred.Groups, sealGID)
		}
		return cred, nil
	}
	return runtimeCredential()
}

func credential(name string) (*syscall.Credential, error) {
	account, err := user.Lookup(name)
	if err != nil {
		return nil, err
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil || uid < 0 {
		return nil, errors.New("account")
	}
	gid, err := strconv.Atoi(account.Gid)
	if err != nil || gid < 0 {
		return nil, errors.New("account")
	}
	return &syscall.Credential{
		Uid:         uint32(uid),
		Gid:         uint32(gid),
		Groups:      []uint32{uint32(gid)},
		NoSetGroups: false,
	}, nil
}

// RuntimeUID returns the runtime account UID when this process is root or
// running as the dedicated CastletUser supervisor account.
func RuntimeUID() (int, bool) {
	euid := os.Geteuid()
	allowed := euid == 0
	if !allowed {
		if ccred, err := credential(CastletUser); err == nil && euid == int(ccred.Uid) {
			allowed = true
		}
	}
	if !allowed {
		return 0, false
	}
	cred, err := credential(RuntimeUser)
	if err != nil {
		return 0, false
	}
	return int(cred.Uid), true
}

// DesktopUID returns the isolated desktop account UID when that account exists.
func DesktopUID() (int, bool) {
	cred, err := credential(DesktopUser)
	if err != nil {
		return 0, false
	}
	return int(cred.Uid), true
}

// ApplyRuntime starts cmd as the runtime account when this process is root.
// A non-root process is unchanged.
func ApplyRuntime(cmd *exec.Cmd) error {
	if cmd == nil || os.Geteuid() != 0 {
		return nil
	}
	cred, err := runtimeCredential()
	if err != nil {
		return err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Credential = cred
	return nil
}

// ApplyTool starts cmd as the tool account when this process is root.
// The child is its own process group and dies with this process.
func ApplyTool(cmd *exec.Cmd) error {
	if cmd == nil || os.Geteuid() != 0 {
		return nil
	}
	cred, err := credential(ToolUser)
	if err != nil {
		return err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Credential = cred
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
	return nil
}

// applyRuntimeStream starts cmd as the runtime account without castseal so
// castlet can stream runtime-owned 0600 workspace/memory files during archive
// export. The child is its own process group and dies with this process.
func applyRuntimeStream(cmd *exec.Cmd) error {
	if cmd == nil || os.Geteuid() != 0 {
		return nil
	}
	cred, err := credential(RuntimeUser)
	if err != nil {
		return err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Credential = cred
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
	return nil
}

// desktopCredential returns the isolated desktop account, falling back to the
// tool account when the container image does not define a separate desktop user.
// It never returns the runtime account.
func desktopCredential() (*syscall.Credential, error) {
	if cred, err := credential(DesktopUser); err == nil {
		groups := []uint32{cred.Gid}
		if g, err := user.LookupGroup("castwork"); err == nil {
			if gid, err := strconv.Atoi(g.Gid); err == nil && gid >= 0 && uint32(gid) != cred.Gid {
				groups = append(groups, uint32(gid))
			}
		}
		cred.Groups = groups
		return cred, nil
	}
	return credential(ToolUser)
}

// ApplyDesktop starts cmd as the isolated desktop account when this process is root.
func ApplyDesktop(cmd *exec.Cmd) error {
	if cmd == nil || os.Geteuid() != 0 {
		return nil
	}
	cred, err := desktopCredential()
	if err != nil {
		return err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Credential = cred
	cmd.SysProcAttr.Setsid = true
	return nil
}

// OwnRuntime gives path to the runtime account when this process is root.
func OwnRuntime(path string) {
	if os.Geteuid() != 0 || path == "" {
		return
	}
	cred, err := credential(RuntimeUser)
	if err != nil {
		return
	}
	_ = os.Chown(path, int(cred.Uid), int(cred.Gid))
}

// ShareCastwork sets the group of an open file to castwork when allowed.
// Both root and a non-root owner who belongs to castwork (such as castlet)
// can assign the shared group; EPERM in other environments is ignored.
func ShareCastwork(fd int) {
	if fd < 0 {
		return
	}
	gid, ok := lookupGroupID(WorkGroup)
	if !ok {
		return
	}
	_ = syscall.Fchown(fd, -1, int(gid))
}

// ShareSeal sets the group of an open file or directory to castseal when
// allowed so RuntimeUser can read sealed files under /app/.cast.
func ShareSeal(fd int) {
	if fd < 0 {
		return
	}
	gid, ok := lookupGroupID(SealGroup)
	if !ok {
		return
	}
	_ = syscall.Fchown(fd, -1, int(gid))
}
