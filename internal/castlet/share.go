package castlet

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/scott/castbot/internal/tooliso"
	"golang.org/x/sys/unix"
)

// Files castlet writes under the agent directory are group-readable by
// castwork. Private state outside that directory stays mode 0700.
const (
	agentFileMode = 0o660
	agentDirMode  = 0o2770
)

func agentSharedMode(archived os.FileMode) os.FileMode {
	mode := os.FileMode(agentFileMode)
	if archived&0o111 != 0 {
		mode |= 0o110
	}
	return mode
}

func agentRel(agentDir, full string) (string, bool) {
	agentDir = filepath.Clean(agentDir)
	full = filepath.Clean(full)
	if agentDir == "." || agentDir == "" || agentDir == string(filepath.Separator) {
		return "", false
	}
	if full == agentDir {
		return ".", true
	}
	if !strings.HasPrefix(full, agentDir+string(os.PathSeparator)) {
		return "", false
	}
	return full[len(agentDir)+1:], true
}

// openShared opens a file under the agent directory for writing.
// O_TRUNC is applied with ftruncate only after the mode check succeeds.
// mode is passed to open only when the file may be created.
func openShared(agentDir, rel string, flags int, mode uint32) (*os.File, error) {
	trunc := flags&os.O_TRUNC != 0
	flags &^= os.O_TRUNC
	openMode := mode
	if flags&os.O_CREATE == 0 {
		openMode = 0
	}
	f, err := openOrReplace(agentDir, rel, flags, openMode)
	if err != nil {
		return nil, err
	}
	if err := finishShared(f, mode); err != nil {
		f.Close()
		return nil, err
	}
	if trunc {
		if err := f.Truncate(0); err != nil {
			f.Close()
			return nil, err
		}
	}
	return f, nil
}

// finishShared sets the mode on a descriptor this process owns.
// A file owned by someone else is left unchanged when it is already
// group-writable by the shared group. The path is not used, so a swapped
// link cannot receive the mode.
func finishShared(f *os.File, mode uint32) error {
	if f == nil {
		return errors.New("path")
	}
	if mode == 0 {
		mode = uint32(agentFileMode)
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &st); err != nil {
		return err
	}
	if st.Nlink > 1 {
		return syscall.EPERM
	}
	if int(st.Uid) != os.Getuid() {
		if groupWritableShared(st) {
			return nil
		}
		return syscall.EPERM
	}
	if err := syscall.Fchmod(int(f.Fd()), mode); err != nil {
		return err
	}
	gid, ok := castworkGID()
	if !ok {
		return nil
	}
	if err := syscall.Fchown(int(f.Fd()), -1, gid); err != nil && !errors.Is(err, syscall.EPERM) {
		return err
	}
	return nil
}

// openOrReplace returns a descriptor for a new inode when the current
// name has extra links or cannot be opened (for example, a 0600 file created
// by RuntimeUser or ToolUser under umask 0077). A single link we do not own
// that we can open is left for finishShared.
func openOrReplace(agentDir, rel string, flags int, mode uint32) (*os.File, error) {
	f, err := tooliso.CreateUnder(agentDir, rel, flags, mode)
	if err != nil {
		if (errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM)) && flags&os.O_CREATE != 0 && isRegularAt(agentDir, rel) {
			if rm := tooliso.RemoveUnder(agentDir, rel); rm != nil {
				return nil, err
			}
			return tooliso.CreateUnder(agentDir, rel, flags|os.O_EXCL, mode)
		}
		return nil, err
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &st); err != nil {
		f.Close()
		return nil, err
	}
	if st.Mode&syscall.S_IFMT == syscall.S_IFDIR {
		f.Close()
		return nil, syscall.EISDIR
	}
	if st.Nlink > 1 {
		f.Close()
		if err := tooliso.RemoveUnder(agentDir, rel); err != nil {
			return nil, err
		}
		return tooliso.CreateUnder(agentDir, rel, flags|os.O_EXCL, mode)
	}
	return f, nil
}

func isRegularAt(agentDir, rel string) bool {
	full := filepath.Join(agentDir, filepath.FromSlash(rel))
	info, err := os.Lstat(full)
	return err == nil && info.Mode().IsRegular()
}

var streamSeq atomic.Uint64

// openDirUnder opens rel inside root by walking every path segment with
// O_DIRECTORY|O_NOFOLLOW so an intermediate symlink can never be followed.
// When create is true, missing segments are created with mode.
func openDirUnder(root, rel string, create bool, mode uint32) (int, error) {
	if create {
		if err := os.MkdirAll(root, 0o755); err != nil {
			return -1, err
		}
	}
	curFD, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	rel = filepath.ToSlash(filepath.Clean(rel))
	if rel == "." || rel == "" {
		return curFD, nil
	}
	if strings.HasPrefix(rel, "/") || rel == ".." || strings.HasPrefix(rel, "../") {
		_ = unix.Close(curFD)
		return -1, errors.New("path")
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			_ = unix.Close(curFD)
			return -1, errors.New("path")
		}
		created := false
		if create {
			if err := unix.Mkdirat(curFD, seg, mode); err == nil {
				created = true
			} else if !errors.Is(err, syscall.EEXIST) {
				_ = unix.Close(curFD)
				return -1, err
			}
		}
		nextFD, err := unix.Openat(curFD, seg, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(curFD)
		if err != nil {
			return -1, err
		}
		if created {
			tooliso.ShareCastwork(nextFD)
			_ = unix.Fchmod(nextFD, mode|syscall.S_ISGID)
		}
		curFD = nextFD
	}
	return curFD, nil
}

// chmodDirUnder sets a directory mode under root without following any
// intermediate or final symlink.
func chmodDirUnder(root, rel string, mode os.FileMode) error {
	fd, err := openDirUnder(root, rel, false, 0)
	if err != nil {
		return err
	}
	tooliso.ShareCastwork(fd)
	umode := uint32(mode.Perm())
	if umode&0o070 != 0 {
		umode |= syscall.S_ISGID
	}
	err = unix.Fchmod(fd, umode)
	cerr := unix.Close(fd)
	if err != nil {
		return err
	}
	return cerr
}

// symlinkUnder creates or replaces a symlink at rel inside root without
// following any intermediate symlink.
func symlinkUnder(root, rel, linkname string) error {
	rel = filepath.ToSlash(filepath.Clean(rel))
	if rel == "" || rel == "." || strings.HasPrefix(rel, "/") || rel == ".." || strings.HasPrefix(rel, "../") {
		return errors.New("path")
	}
	parentRel := filepath.ToSlash(filepath.Dir(filepath.FromSlash(rel)))
	base := filepath.Base(filepath.FromSlash(rel))
	if base == "" || base == "." || base == ".." || strings.Contains(base, "/") {
		return errors.New("path")
	}
	parentFD, err := openDirUnder(root, parentRel, true, 0o755)
	if err != nil {
		return err
	}
	defer unix.Close(parentFD)
	if err := unix.Unlinkat(parentFD, base, 0); err != nil && !errors.Is(err, syscall.ENOENT) {
		return err
	}
	return unix.Symlinkat(linkname, parentFD, base)
}

// writeFreshStreamUnder writes r to a new inode under root/rel and renames it
// onto the leaf name without following any intermediate or final symlink.
func writeFreshStreamUnder(root, rel string, r io.Reader, mode os.FileMode, limit int64) (int64, error) {
	rel = filepath.ToSlash(filepath.Clean(rel))
	if rel == "" || rel == "." || strings.HasPrefix(rel, "/") || rel == ".." || strings.HasPrefix(rel, "../") {
		return 0, errors.New("path")
	}
	parentRel := filepath.ToSlash(filepath.Dir(filepath.FromSlash(rel)))
	name := filepath.Base(filepath.FromSlash(rel))
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
		return 0, errors.New("path")
	}
	parentFD, err := openDirUnder(root, parentRel, true, 0o755)
	if err != nil {
		return 0, err
	}
	defer unix.Close(parentFD)
	tmp := fmt.Sprintf(".castbot-%d-%d", os.Getpid(), streamSeq.Add(1))
	fd, err := unix.Openat(parentFD, tmp, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(mode.Perm()))
	if err != nil {
		return 0, err
	}
	f := os.NewFile(uintptr(fd), tmp)
	n, copyErr := io.Copy(f, io.LimitReader(r, limit))
	if copyErr != nil {
		f.Close()
		_ = unix.Unlinkat(parentFD, tmp, 0)
		return n, copyErr
	}
	tooliso.ShareCastwork(int(f.Fd()))
	if err := syscall.Fchmod(int(f.Fd()), uint32(mode.Perm())); err != nil {
		f.Close()
		_ = unix.Unlinkat(parentFD, tmp, 0)
		return n, err
	}
	if err := f.Close(); err != nil {
		_ = unix.Unlinkat(parentFD, tmp, 0)
		return n, err
	}
	if err := unix.Renameat(parentFD, tmp, parentFD, name); err != nil {
		_ = unix.Unlinkat(parentFD, tmp, 0)
		return n, err
	}
	return n, nil
}

func groupWritableShared(st syscall.Stat_t) bool {
	if st.Mode&0o020 == 0 {
		return false
	}
	if gid, ok := castworkGID(); ok {
		return int(st.Gid) == gid
	}
	return int(st.Gid) == os.Getgid()
}

var (
	castworkOnce sync.Once
	castworkID   int
	castworkOK   bool
)

func castworkGID() (int, bool) {
	castworkOnce.Do(func() {
		grp, err := user.LookupGroup("castwork")
		if err != nil {
			return
		}
		id, err := strconv.Atoi(grp.Gid)
		if err != nil {
			return
		}
		castworkID = id
		castworkOK = true
	})
	return castworkID, castworkOK
}
