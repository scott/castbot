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

// DesktopUser is the isolated account that runs the desktop session.
const DesktopUser = "desktop"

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

// RuntimeUID is the runtime account when this process is root.
func RuntimeUID() (int, bool) {
	if os.Geteuid() != 0 {
		return 0, false
	}
	cred, err := credential(RuntimeUser)
	if err != nil {
		return 0, false
	}
	return int(cred.Uid), true
}

// ApplyRuntime starts cmd as the runtime account when this process is root.
// The group list is only that account's group. A non-root process is unchanged.
func ApplyRuntime(cmd *exec.Cmd) error {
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

// ShareCastwork sets the group of an open file to castwork when this process is root.
func ShareCastwork(fd int) {
	if os.Geteuid() != 0 || fd < 0 {
		return
	}
	grp, err := user.LookupGroup("castwork")
	if err != nil {
		return
	}
	gid, err := strconv.Atoi(grp.Gid)
	if err != nil || gid < 0 {
		return
	}
	_ = syscall.Fchown(fd, -1, gid)
}
