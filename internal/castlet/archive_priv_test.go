package castlet

import (
	"archive/tar"
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestArchiveReportsAnUnreadableFile(t *testing.T) {
	if os.Getenv("CASTBOT_ARCHIVE_CHILD") == "1" {
		archiveChild(t)
		return
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root to drop privileges")
	}
	dir, err := os.MkdirTemp("", "castbot-archive-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	agent := filepath.Join(dir, "agent")
	mem := filepath.Join(agent, "memory")
	if err := os.MkdirAll(mem, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, agent, mem} {
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(mem, "aaa.md"), []byte("plain-ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(mem, "notes.md")
	if err := os.WriteFile(note, []byte("agent-note"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(note, 999, 998); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(note, 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "archive.test")
	if err := copyTestBinary(bin); err != nil {
		t.Fatal(err)
	}
	runArchiveChild(t, bin, dir, "missing", filepath.Join(dir, "missing.sock"))
	sock := filepath.Join(dir, "tool.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := os.Chmod(sock, 0o666); err != nil {
		t.Fatal(err)
	}
	go serveArchiveFrames(ln, []byte("agent-note"))
	runArchiveChild(t, bin, dir, "stream", sock)
}

func runArchiveChild(t *testing.T, bin, dir, mode, sock string) {
	t.Helper()
	cmd := exec.Command(bin, "-test.run=^TestArchiveReportsAnUnreadableFile$", "-test.v")
	cmd.Env = []string{
		"CASTBOT_ARCHIVE_CHILD=1",
		"CASTBOT_ARCHIVE_DIR=" + dir,
		"CASTBOT_ARCHIVE_MODE=" + mode,
		"CASTBOT_TOOL_SOCK=" + sock,
		"PATH=" + os.Getenv("PATH"),
		"HOME=/tmp",
		"TMPDIR=/tmp",
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: 65534, Gid: 65534, Groups: []uint32{65534}},
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", mode, err, out)
	}
}

func archiveChild(t *testing.T) {
	dir := os.Getenv("CASTBOT_ARCHIVE_DIR")
	sup := testSup(t, filepath.Join(dir, "agent"))
	rec := authed(t, sup, http.MethodGet, "/castlet/archive", nil)
	body := rec.Body.String()
	if os.Getenv("CASTBOT_ARCHIVE_MODE") == "missing" {
		if rec.Code != http.StatusConflict || !strings.Contains(body, "unreadable memory/notes.md") {
			t.Fatalf("status %d %q", rec.Code, body)
		}
		if strings.Contains(body, "unreadable memory/aaa.md") || strings.Contains(body, "agent-note") || strings.Contains(body, "plain-ok") {
			t.Fatalf("body leaked %q", body)
		}
		return
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %q", rec.Code, body)
	}
	tr := tar.NewReader(strings.NewReader(body))
	found := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		buf, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Name == "memory/notes.md" && string(buf) == "agent-note" {
			found = true
		}
	}
	if !found {
		t.Fatal("notes missing from the archive")
	}
}

func serveArchiveFrames(ln net.Listener, body []byte) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer c.Close()
			buf := make([]byte, 4096)
			_, _ = c.Read(buf)
			writeTestFrame(c, 3, body)
			var code [4]byte
			writeTestFrame(c, 5, code[:])
		}(conn)
	}
}

func writeTestFrame(w io.Writer, kind byte, payload []byte) {
	buf := make([]byte, 5+len(payload))
	buf[0] = kind
	binary.BigEndian.PutUint32(buf[1:5], uint32(len(payload)))
	copy(buf[5:], payload)
	_, _ = w.Write(buf)
}

func TestArchiveImportsReadOnlyLocalDir(t *testing.T) {
	if os.Getenv("CASTBOT_DIRMODE_CHILD") == "1" {
		importReadOnlyLocalDir(t)
		return
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root to drop privileges")
	}
	dir, err := os.MkdirTemp("", "castbot-dirmode-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dir, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "dirmode.test")
	if err := copyTestBinary(bin); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-test.run=^TestArchiveImportsReadOnlyLocalDir$", "-test.v")
	cmd.Env = []string{
		"CASTBOT_DIRMODE_CHILD=1",
		"CASTBOT_ARCHIVE_DIR=" + dir,
		"PATH=" + os.Getenv("PATH"),
		"HOME=/tmp",
		"TMPDIR=/tmp",
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: 65534, Gid: 65534, Groups: []uint32{65534}},
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func importReadOnlyLocalDir(t *testing.T) {
	dir := os.Getenv("CASTBOT_ARCHIVE_DIR")
	sup := testSup(t, filepath.Join(dir, "agent"))
	raw := tarBytes(t,
		&tar.Header{Name: "local/mod/", Mode: 0o550, Typeflag: tar.TypeDir, Format: tar.FormatPAX}, nil,
		&tar.Header{Name: "local/mod/sub/", Mode: 0o550, Typeflag: tar.TypeDir, Format: tar.FormatPAX}, nil,
		&tar.Header{Name: "local/mod/sub/pkg.go", Mode: 0o440, Size: 5, Typeflag: tar.TypeReg, Format: tar.FormatPAX}, []byte("hello"),
	)
	rec := authed(t, sup, http.MethodPut, "/castlet/archive", bytes.NewReader(raw))
	if rec.Code != http.StatusOK {
		t.Fatalf("import %d %s", rec.Code, rec.Body.String())
	}
	got, err := os.ReadFile(filepath.Join(dir, ".local", "mod", "sub", "pkg.go"))
	if err != nil || string(got) != "hello" {
		t.Fatalf("file %q %v", got, err)
	}
	for _, rel := range []string{"mod", "mod/sub"} {
		info, err := os.Lstat(filepath.Join(dir, ".local", rel))
		if err != nil || info.Mode().Perm() != 0o550 {
			t.Fatalf("dir %s mode %v %v", rel, info, err)
		}
	}
	info, err := os.Lstat(filepath.Join(dir, ".local", "mod", "sub", "pkg.go"))
	if err != nil || info.Mode().Perm() != 0o440 {
		t.Fatalf("file mode %v %v", info, err)
	}
}

func TestArchiveDefersReadOnlyLocalDir(t *testing.T) {
	if os.Getenv("CASTBOT_PART_CHILD") == "1" {
		dir := os.Getenv("CASTBOT_ARCHIVE_DIR")
		sup := testSup(t, filepath.Join(dir, "agent"))
		deferLocalDir(t, sup, dir)
		return
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root to drop privileges")
	}
	dir, err := os.MkdirTemp("", "castbot-dirpart-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dir, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "dirpart.test")
	if err := copyTestBinary(bin); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-test.run=^TestArchiveDefersReadOnlyLocalDir$", "-test.v")
	cmd.Env = []string{
		"CASTBOT_PART_CHILD=1",
		"CASTBOT_ARCHIVE_DIR=" + dir,
		"PATH=" + os.Getenv("PATH"),
		"HOME=/tmp",
		"TMPDIR=/tmp",
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: 65534, Gid: 65534, Groups: []uint32{65534}},
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func copyTestBinary(dst string) error {
	src, err := os.Executable()
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
