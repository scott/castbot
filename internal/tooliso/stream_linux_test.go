//go:build linux

package tooliso

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestStreamFileReadsARegularFile(t *testing.T) {
	if os.Getenv("CASTBOT_STREAM_CHILD") == "1" {
		streamChild(t)
		return
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root to drop privileges")
	}
	dir, err := os.MkdirTemp("", "castbot-stream-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(dir, "notes.md")
	if err := os.WriteFile(note, []byte("agent-note"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(note, filepath.Join(dir, "link.md")); err != nil {
		t.Fatal(err)
	}
	outDir, err := os.MkdirTemp("", "castbot-stream-out-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(outDir) })
	if err := os.Chmod(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(outDir, "secret.txt")
	if err := os.WriteFile(outside, []byte("outside-note"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "stream.test")
	if err := copyExecutable(bin); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-test.run=^TestStreamFileReadsARegularFile$", "-test.v")
	cmd.Env = []string{
		"CASTBOT_STREAM_CHILD=1",
		"CASTBOT_TOOLRUN_TEST=1",
		"CASTBOT_STREAM_DIR=" + dir,
		"CASTBOT_STREAM_OUT=" + outside,
		"PATH=" + os.Getenv("PATH"),
		"HOME=/tmp",
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: 65534, Gid: 65534, Groups: []uint32{65534}},
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func streamChild(t *testing.T) {
	dir := os.Getenv("CASTBOT_STREAM_DIR")
	code, stdout, stderr := runStream(dir, filepath.Join(dir, "notes.md"))
	if code != 0 || stdout != "agent-note" {
		t.Fatalf("read %d %q %q", code, stdout, stderr)
	}
	code, stdout, stderr = runStream(dir, filepath.Join(dir, "link.md"))
	if code == 0 || stdout != "" || !strings.Contains(stderr, "path refused") {
		t.Fatalf("symlink %d %q %q", code, stdout, stderr)
	}
	code, stdout, stderr = runStream(dir, os.Getenv("CASTBOT_STREAM_OUT"))
	if code == 0 || stdout != "" || !strings.Contains(stderr, "path refused") {
		t.Fatalf("outside %d %q %q", code, stdout, stderr)
	}
}

func runStream(dir, path string) (int, string, string) {
	_ = os.Setenv("CAST_AGENT_DIR", dir)
	_ = os.Setenv("CASTBOT_TOOLRUN_TEST", "1")
	outR, outW, err := os.Pipe()
	if err != nil {
		return 1, "", err.Error()
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		return 1, "", err.Error()
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	code := RunFile([]string{"stream", path})
	outW.Close()
	errW.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	got, _ := io.ReadAll(outR)
	errGot, _ := io.ReadAll(errR)
	return code, string(got), string(errGot)
}

func TestStreamAsToolReadsFrames(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "tool.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got := make(chan []byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		line, _ := br.ReadBytes('\n')
		got <- append([]byte(nil), line...)
		if err := writeFrame(conn, frameOut, []byte("agent-note")); err != nil {
			return
		}
		var code [4]byte
		_ = writeFrame(conn, frameExit, code[:])
	}()
	t.Setenv("CASTBOT_TOOL_SOCK", sock)
	rc, err := streamAsTool("/app/agent/memory/notes.md", "/app/agent/memory")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	body, err := io.ReadAll(rc)
	if err != nil || string(body) != "agent-note" {
		t.Fatalf("%q %v", body, err)
	}
	var req toolRequest
	select {
	case line := <-got:
		if err := json.Unmarshal(line, &req); err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no request")
	}
	if len(req.Argv) != 2 || req.Argv[0] != "stream" || req.Argv[1] != "/app/agent/memory/notes.md" || !req.File {
		t.Fatalf("%+v", req)
	}
	if !hasEnv(req.Env, "CAST_AGENT_DIR=/app/agent/memory") || !hasEnv(req.Env, "CASTBOT_READ_ROOTS=/app/agent/memory") {
		t.Fatalf("%v", req.Env)
	}
}

func TestOpenUnderDoesNotFollowASymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(target, []byte("secret-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "notes.md")); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "tool.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	dialed := make(chan struct{}, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			dialed <- struct{}{}
			conn.Close()
		}
	}()
	t.Setenv("CASTBOT_TOOL_SOCK", sock)
	rc, err := OpenUnder(dir, "notes.md")
	if rc != nil {
		rc.Close()
	}
	if err == nil {
		t.Fatal("opened a symlink")
	}
	select {
	case <-dialed:
		t.Fatal("symlink dialed the tool socket")
	case <-time.After(200 * time.Millisecond):
	}
}

func hasEnv(env []string, want string) bool {
	for _, item := range env {
		if item == want {
			return true
		}
	}
	return false
}

func copyExecutable(dst string) error {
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
