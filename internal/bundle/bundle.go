// Package bundle is the agent directory castlet writes at boot.
// The bytes are a tar of agent.yaml, instructions.md, and optional mcp shim
// files. The sha256 is of those bytes, so a reload can tell a new version
// from the one on disk. Shim files name a command. They do not hold a token.
package bundle

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/scott/castbot/internal/agentskill"
	"github.com/scott/castbot/internal/chattool"
	"github.com/scott/castbot/internal/desktoptool"
	"github.com/scott/castbot/internal/docstool"
	"github.com/scott/castbot/internal/grouptool"
	"github.com/scott/castbot/internal/machinetool"
	"github.com/scott/castbot/internal/memorytool"
	"github.com/scott/castbot/internal/pagetool"
	"github.com/scott/castbot/internal/routinetool"
	"github.com/scott/castbot/internal/secretask"
	"github.com/scott/castbot/internal/selftool"
	"github.com/scott/castbot/internal/settingstool"
)

const (
	yamlName = "agent.yaml"
	instName = "instructions.md"
)

// Archive builds a deterministic tar and its sha256.
func Archive(yaml, instructions string) ([]byte, string, error) {
	return ArchiveFiles(yaml, instructions, nil)
}

// ArchiveFiles adds mcp shim files and the served skill files.
// A shim name must be mcp/<name>.yaml. Skill paths are agentskill.SkillFile,
// routinetool.SkillFile, secretask.SkillFile, selftool.SkillFile,
// grouptool.SkillFile, machinetool.SkillFile, chattool.SkillFile,
// settingstool.SkillFile, pagetool.SkillFile, desktoptool.SkillFile, and
// docstool.SkillFile.
// A nil or empty map matches
// Archive of the two main files.
func ArchiveFiles(yaml, instructions string, extras map[string]string) ([]byte, string, error) {
	if yaml == "" || instructions == "" {
		return nil, "", errors.New("bundle is missing agent.yaml or instructions.md")
	}
	var names []string
	for name, body := range extras {
		if !safeExtra(name) || strings.Contains(body, "\x00") {
			return nil, "", errors.New("bundle extra")
		}
		names = append(names, name)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := write(tw, yamlName, []byte(yaml)); err != nil {
		return nil, "", err
	}
	if err := write(tw, instName, []byte(instructions)); err != nil {
		return nil, "", err
	}
	for _, name := range names {
		if err := write(tw, name, []byte(extras[name])); err != nil {
			return nil, "", err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:]), nil
}

func safeExtra(name string) bool {
	if strings.Contains(name, "..") || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") {
		return false
	}
	if name == agentskill.SkillFile || name == routinetool.SkillFile || name == secretask.SkillFile || name == selftool.SkillFile || name == grouptool.SkillFile || name == machinetool.SkillFile || name == chattool.SkillFile || name == settingstool.SkillFile || name == pagetool.SkillFile || name == desktoptool.SkillFile || name == docstool.SkillFile || name == memorytool.SkillFile {
		return true
	}
	if _, ok := IsCustomSkillFile(name); ok {
		return true
	}
	rest, ok := strings.CutPrefix(name, "mcp/")
	if !ok || rest == "" || strings.Contains(rest, "/") {
		return false
	}
	return strings.HasSuffix(rest, ".yaml")
}

// ValidCustomSkillSlug reports whether slug is a safe, non-builtin custom
// skill slug (2 to 48 lowercase ASCII letters, digits, and single hyphens).
func ValidCustomSkillSlug(slug string) bool {
	if len(slug) < 2 || len(slug) > 48 {
		return false
	}
	if isBuiltinSkillSlug(slug) {
		return false
	}
	prevHyphen := false
	for i := 0; i < len(slug); i++ {
		c := slug[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			prevHyphen = false
			continue
		}
		if c == '-' && i > 0 && i < len(slug)-1 && !prevHyphen {
			prevHyphen = true
			continue
		}
		return false
	}
	return true
}

func isBuiltinSkillSlug(slug string) bool {
	switch slug {
	case agentskill.SkillName, routinetool.SkillName, secretask.SkillName,
		selftool.SkillName, grouptool.SkillName, machinetool.SkillName,
		chattool.SkillName, settingstool.SkillName, pagetool.SkillName,
		desktoptool.SkillName, docstool.SkillName, memorytool.SkillName:
		return true
	default:
		return false
	}
}

// CustomSkillFile returns the bundle path skills/<slug>/SKILL.md when slug is
// a valid custom skill slug.
func CustomSkillFile(slug string) (string, bool) {
	if !ValidCustomSkillSlug(slug) {
		return "", false
	}
	return "skills/" + slug + "/SKILL.md", true
}

// IsCustomSkillFile reports whether name is a validated custom skill path of
// the form skills/<slug>/SKILL.md and returns the slug.
func IsCustomSkillFile(name string) (string, bool) {
	rest, ok := strings.CutPrefix(name, "skills/")
	if !ok {
		return "", false
	}
	slug, ok := strings.CutSuffix(rest, "/SKILL.md")
	if !ok || strings.Contains(slug, "/") {
		return "", false
	}
	if !ValidCustomSkillSlug(slug) {
		return "", false
	}
	return slug, true
}

func write(tw *tar.Writer, name string, body []byte) error {
	hdr := &tar.Header{
		Name:     name,
		Mode:     0o644,
		Size:     int64(len(body)),
		ModTime:  time.Unix(0, 0).UTC(),
		Typeflag: tar.TypeReg,
		Format:   tar.FormatUSTAR,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write(body)
	return err
}

// Read pulls agent.yaml and instructions.md out of a bundle tar.
func Read(raw []byte) (string, string, error) {
	tr := tar.NewReader(bytes.NewReader(raw))
	var yaml, instructions string
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", "", err
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != '\x00' {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(tr, 1<<20))
		if err != nil {
			return "", "", err
		}
		switch hdr.Name {
		case yamlName:
			yaml = string(body)
		case instName:
			instructions = string(body)
		}
	}
	if yaml == "" || instructions == "" {
		return "", "", errors.New("bundle is missing agent.yaml or instructions.md")
	}
	return yaml, instructions, nil
}

// Install writes the bundle into dir and creates workspace and memory.
// It leaves files already in those two directories alone. A symlink at a
// bundle path is replaced rather than followed.
func Install(dir string, raw []byte) error {
	files, err := Files(raw)
	if err != nil {
		return err
	}
	if files[yamlName] == nil || files[instName] == nil {
		return errors.New("bundle is missing agent.yaml or instructions.md")
	}
	info, err := os.Lstat(dir)
	if err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.IsDir()) {
		return errors.New("bundle path")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	rootFD, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(rootFD)
	for name, body := range files {
		if err := writeUnderFD(rootFD, name, body, 0o640); err != nil {
			return err
		}
	}
	for _, sub := range []string{"workspace", "memory"} {
		if err := unix.Mkdirat(rootFD, sub, 0o770); err != nil && !errors.Is(err, syscall.EEXIST) {
			return err
		}
		subFD, err := unix.Openat(rootFD, sub, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return errors.New("bundle path")
		}
		err = fchmodOwnedFD(subFD, 0o2770)
		_ = unix.Close(subFD)
		if err != nil {
			return err
		}
	}
	return nil
}

// Files returns the regular files in a bundle, keyed by their tar names.
func Files(raw []byte) (map[string][]byte, error) {
	tr := tar.NewReader(bytes.NewReader(raw))
	out := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != '\x00' {
			continue
		}
		name := hdr.Name
		if name != yamlName && name != instName && !safeExtra(name) {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(tr, 1<<20))
		if err != nil {
			return nil, err
		}
		out[name] = append([]byte(nil), body...)
	}
}

// writeUnderFD traverses every directory segment relative to rootFD using
// O_DIRECTORY|O_NOFOLLOW so an intermediate symlink cannot redirect writes or
// chmods outside the bundle directory.
func writeUnderFD(rootFD int, name string, body []byte, mode os.FileMode) error {
	name = filepath.Clean(name)
	if name == "." || name == "" || filepath.IsAbs(name) || strings.HasPrefix(name, "..") {
		return errors.New("bundle path")
	}
	parts := strings.Split(name, string(os.PathSeparator))
	curFD := rootFD
	closeCur := false
	defer func() {
		if closeCur {
			_ = unix.Close(curFD)
		}
	}()
	for i, part := range parts[:len(parts)-1] {
		if part == "" || part == "." || part == ".." {
			return errors.New("bundle path")
		}
		rel := strings.Join(parts[:i+1], string(os.PathSeparator))
		dirMode := bundleDirModeRel(rel)
		if err := unix.Mkdirat(curFD, part, uint32(dirMode)); err != nil && !errors.Is(err, syscall.EEXIST) {
			return err
		}
		nextFD, err := unix.Openat(curFD, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return errors.New("bundle path")
		}
		if err := fchmodOwnedFD(nextFD, uint32(dirMode)); err != nil {
			_ = unix.Close(nextFD)
			return err
		}
		if closeCur {
			_ = unix.Close(curFD)
		}
		curFD = nextFD
		closeCur = true
	}
	part := parts[len(parts)-1]
	if part == "" || part == "." || part == ".." {
		return errors.New("bundle path")
	}
	return writeNoFollowFD(curFD, part, body, mode)
}

func bundleDirModeRel(rel string) uint32 {
	if rel == "skills" || strings.HasPrefix(rel, "skills"+string(os.PathSeparator)) || rel == "mcp" || strings.HasPrefix(rel, "mcp"+string(os.PathSeparator)) {
		return 0o2750
	}
	return 0o700
}

var writeSeq atomic.Uint64

// writeNoFollowFD writes body to a new inode in parentFD and renames it onto
// name. An existing inode is not modified and name is not followed.
func writeNoFollowFD(parentFD int, name string, body []byte, mode os.FileMode) error {
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
		return errors.New("path")
	}
	tmp := fmt.Sprintf(".castbot-%d-%d", os.Getpid(), writeSeq.Add(1))
	fd, err := unix.Openat(parentFD, tmp, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(mode.Perm()))
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), tmp)
	if _, werr := f.Write(body); werr != nil {
		f.Close()
		_ = unix.Unlinkat(parentFD, tmp, 0)
		return werr
	}
	shareCastwork(int(f.Fd()))
	if err := syscall.Fchmod(int(f.Fd()), uint32(mode.Perm())); err != nil {
		f.Close()
		_ = unix.Unlinkat(parentFD, tmp, 0)
		return err
	}
	if err := f.Close(); err != nil {
		_ = unix.Unlinkat(parentFD, tmp, 0)
		return err
	}
	if err := unix.Renameat(parentFD, tmp, parentFD, name); err != nil {
		_ = unix.Unlinkat(parentFD, tmp, 0)
		return err
	}
	return nil
}

// fchmodOwnedFD changes an open directory descriptor this process owns.
func fchmodOwnedFD(fd int, mode uint32) error {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return err
	}
	if int(st.Uid) != os.Getuid() {
		return nil
	}
	shareCastwork(fd)
	if uint32(st.Mode)&0o7777 == mode&0o7777 {
		return nil
	}
	if err := syscall.Fchmod(fd, mode); err != nil && !errors.Is(err, syscall.EPERM) {
		return err
	}
	return nil
}

// shareCastwork sets the group to castwork when allowed.
// Both root and a non-root owner in castwork (such as castlet) can assign the
// shared group; EPERM in other environments is ignored.
func shareCastwork(fd int) {
	if fd < 0 {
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

// Sum is the sha256 of the bundle bytes.
func Sum(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
