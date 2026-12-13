package castlet

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scott/castbot/internal/runtime"
)

func TestArchiveKeepsModeSymlinkAndLocal(t *testing.T) {
	oldDir := t.TempDir()
	agent := filepath.Join(oldDir, "agent")
	if err := os.MkdirAll(filepath.Join(agent, "workspace", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agent, "workspace", "bin", "tool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agent, "workspace", "inside.txt"), []byte("in"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("inside.txt", filepath.Join(agent, "workspace", "link")); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(agent, "workspace", "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(agent, "memory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agent, "memory", "note.txt"), []byte("remember"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(oldDir, ".local", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, ".local", "bin", "pkg"), []byte("pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	sup := testSup(t, agent)
	rec := authed(t, sup, "GET", "/castlet/archive", nil)
	if rec.Code != 200 {
		t.Fatalf("export %d", rec.Code)
	}
	body := rec.Body.Bytes()
	sawLink := false
	sawOut := false
	tr := tar.NewReader(bytes.NewReader(body))
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		if hdr.Name == "workspace/link" && hdr.Typeflag == tar.TypeSymlink && hdr.Linkname == "inside.txt" {
			sawLink = true
		}
		if hdr.Name == "workspace/out" && hdr.Typeflag == tar.TypeSymlink && hdr.Linkname == outside {
			sawOut = true
			var buf bytes.Buffer
			_, _ = buf.ReadFrom(tr)
			if buf.Len() != 0 {
				t.Fatal("followed a symlink")
			}
		}
		if bytes.Contains([]byte(hdr.Name), []byte("secret")) {
			t.Fatal("archive named the secret file")
		}
	}
	if !sawLink || !sawOut {
		t.Fatalf("link %v out %v", sawLink, sawOut)
	}
	newRoot := t.TempDir()
	newAgent := filepath.Join(newRoot, "agent")
	dst := testSup(t, newAgent)
	put := authed(t, dst, "PUT", "/castlet/archive", bytes.NewReader(body))
	if put.Code != 200 {
		t.Fatalf("import %d %s", put.Code, put.Body.String())
	}
	got, err := os.ReadFile(filepath.Join(newAgent, "workspace", "bin", "tool"))
	if err != nil || string(got) != "#!/bin/sh\n" {
		t.Fatalf("tool %q %v", got, err)
	}
	info, err := os.Stat(filepath.Join(newAgent, "workspace", "bin", "tool"))
	if err != nil || info.Mode().Perm() != 0o770 {
		t.Fatalf("mode %v %v", info, err)
	}
	target, err := os.Readlink(filepath.Join(newAgent, "workspace", "link"))
	if err != nil || target != "inside.txt" {
		t.Fatalf("link %q %v", target, err)
	}
	target, err = os.Readlink(filepath.Join(newAgent, "workspace", "out"))
	if err != nil || target != outside {
		t.Fatalf("out link %q %v", target, err)
	}
	if _, err := os.Stat(filepath.Join(newRoot, "secret")); !os.IsNotExist(err) {
		t.Fatal("import wrote through the symlink")
	}
	pkg, err := os.ReadFile(filepath.Join(newRoot, ".local", "bin", "pkg"))
	if err != nil || string(pkg) != "pkg" {
		t.Fatalf("local %q %v", pkg, err)
	}
	note, err := os.ReadFile(filepath.Join(newAgent, "memory", "note.txt"))
	if err != nil || string(note) != "remember" {
		t.Fatalf("memory %q %v", note, err)
	}
}

func TestArchiveRejectsEscapeAndSymlinkWrite(t *testing.T) {
	root := t.TempDir()
	agent := filepath.Join(root, "agent")
	sup := testSup(t, agent)
	outside := filepath.Join(root, "pwned")
	raw := tarBytes(t, &tar.Header{Name: "workspace/../../pwned", Mode: 0o644, Size: 4, Typeflag: tar.TypeReg, Format: tar.FormatPAX}, []byte("nope"))
	rec := authed(t, sup, "PUT", "/castlet/archive", bytes.NewReader(raw))
	if rec.Code == 200 {
		t.Fatal("escape was accepted")
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Fatal("escape wrote a file")
	}
	link := tarBytes(t,
		&tar.Header{Name: "workspace/jump", Mode: 0o777, Typeflag: tar.TypeSymlink, Linkname: outside, Format: tar.FormatPAX}, nil,
		&tar.Header{Name: "workspace/jump/evil", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg, Format: tar.FormatPAX}, []byte("bad"),
	)
	rec = authed(t, sup, "PUT", "/castlet/archive", bytes.NewReader(link))
	if rec.Code == 200 {
		t.Fatal("write through symlink was accepted")
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Fatal("symlink write escaped")
	}
}

func TestArchiveLimitRejectsALargeBody(t *testing.T) {
	sup := testSup(t, filepath.Join(t.TempDir(), "agent"))
	raw := tarBytes(t, &tar.Header{Name: "workspace/big.txt", Mode: 0o644, Size: 80, Typeflag: tar.TypeReg, Format: tar.FormatPAX}, bytes.Repeat([]byte("a"), 80))
	req := httptest.NewRequest(http.MethodPut, "/castlet/archive", bytes.NewReader(raw))
	req.Header.Set("X-Cast-Authorization", "Bearer agent-token")
	req.Header.Set(archiveLimitHeader, "40")
	rec := httptest.NewRecorder()
	sup.ServeHTTP(rec, req)
	if rec.Code != 413 {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestArchiveAppliesReadOnlyModeInOnePiece(t *testing.T) {
	dir := t.TempDir()
	releaseOwnedDirs(t, dir)
	sup := testSup(t, filepath.Join(dir, "agent"))
	raw := tarBytes(t,
		&tar.Header{Name: "local/mod/", Mode: 0o550, Typeflag: tar.TypeDir, Format: tar.FormatPAX}, nil,
		&tar.Header{Name: "local/mod/sub/", Mode: 0o550, Typeflag: tar.TypeDir, Format: tar.FormatPAX}, nil,
		&tar.Header{Name: "local/mod/sub/pkg.go", Mode: 0o440, Size: 5, Typeflag: tar.TypeReg, Format: tar.FormatPAX}, []byte("hello"),
	)
	rec := putArchive(t, sup, raw, true)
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
	if _, err := os.Lstat(filepath.Join(sup.stateDir(), archiveModesFile)); !os.IsNotExist(err) {
		t.Fatalf("mode record %v", err)
	}
}

func TestArchiveDefersReadOnlyModeUntilFinal(t *testing.T) {
	dir := t.TempDir()
	releaseOwnedDirs(t, dir)
	sup := testSup(t, filepath.Join(dir, "agent"))
	deferLocalDir(t, sup, dir)
}

// releaseOwnedDirs puts owner write back on directories before t.TempDir
// removes them. A restored mode of 0550 otherwise blocks that cleanup.
func releaseOwnedDirs(t *testing.T, root string) {
	t.Helper()
	t.Cleanup(func() {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return err
			}
			info, statErr := d.Info()
			if statErr != nil {
				return statErr
			}
			mode := info.Mode().Perm()
			if mode&0o200 != 0 {
				return nil
			}
			return os.Chmod(path, mode|0o200)
		})
		if err != nil {
			t.Errorf("release %s: %v", root, err)
		}
	})
}

func TestArchiveFinalRefusesABadModeRecord(t *testing.T) {
	t.Run("outside", func(t *testing.T) {
		dir := t.TempDir()
		sup := testSup(t, filepath.Join(dir, "agent"))
		outside := filepath.Join(dir, "outside")
		if err := os.Mkdir(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(sup.stateDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal([]storedDir{{Path: outside, Mode: 0o555}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sup.stateDir(), archiveModesFile), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		rec := putArchive(t, sup, tarBytes(t), true)
		if rec.Code == http.StatusOK {
			t.Fatal("outside mode was applied")
		}
		info, err := os.Lstat(outside)
		if err != nil || info.Mode().Perm() != 0o755 {
			t.Fatalf("outside %v %v", info, err)
		}
	})
	t.Run("corrupt", func(t *testing.T) {
		dir := t.TempDir()
		sup := testSup(t, filepath.Join(dir, "agent"))
		if err := os.MkdirAll(sup.stateDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sup.stateDir(), archiveModesFile), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		rec := putArchive(t, sup, tarBytes(t), true)
		if rec.Code == http.StatusOK {
			t.Fatal("corrupt mode record was accepted")
		}
	})
}

func deferLocalDir(t *testing.T, sup *Supervisor, dir string) {
	t.Helper()
	parent := tarBytes(t,
		&tar.Header{Name: "local/mod/", Mode: 0o550, Typeflag: tar.TypeDir, Format: tar.FormatPAX}, nil,
	)
	rec := putArchive(t, sup, parent, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("partial %d %s", rec.Code, rec.Body.String())
	}
	info, err := os.Lstat(filepath.Join(dir, ".local", "mod"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o200 == 0 {
		t.Fatalf("parent closed early %o", info.Mode().Perm())
	}
	record := filepath.Join(sup.stateDir(), archiveModesFile)
	savedRaw, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	info, err = os.Lstat(record)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("record mode %v %v", info, err)
	}
	var saved []storedDir
	if json.Unmarshal(savedRaw, &saved) != nil || len(saved) != 1 || saved[0].Mode != 0o550 {
		t.Fatal("mode record")
	}
	if !strings.HasSuffix(filepath.ToSlash(saved[0].Path), "/.local/mod") {
		t.Fatal("mode record path")
	}
	child := tarBytes(t,
		&tar.Header{Name: "local/mod/sub/", Mode: 0o550, Typeflag: tar.TypeDir, Format: tar.FormatPAX}, nil,
		&tar.Header{Name: "local/mod/sub/pkg.go", Mode: 0o440, Size: 5, Typeflag: tar.TypeReg, Format: tar.FormatPAX}, []byte("hello"),
	)
	rec = putArchive(t, sup, child, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("final %d %s", rec.Code, rec.Body.String())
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
	info, err = os.Lstat(filepath.Join(dir, ".local", "mod", "sub", "pkg.go"))
	if err != nil || info.Mode().Perm() != 0o440 {
		t.Fatalf("file mode %v %v", info, err)
	}
	if _, err := os.Lstat(record); !os.IsNotExist(err) {
		t.Fatalf("record kept %v", err)
	}
}

func putArchive(t *testing.T, sup *Supervisor, raw []byte, final bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/castlet/archive", bytes.NewReader(raw))
	req.Header.Set("X-Cast-Authorization", "Bearer agent-token")
	if !final {
		req.Header.Set(archiveFinalHeader, "0")
	}
	rec := httptest.NewRecorder()
	sup.ServeHTTP(rec, req)
	return rec
}

func testSup(t *testing.T, agent string) *Supervisor {
	t.Helper()
	echo := runtime.NewEcho(runtime.EchoOptions{Name: "Atlas"})
	t.Cleanup(echo.Close)
	up := httptest.NewServer(echo)
	t.Cleanup(up.Close)
	sup, err := New(Config{Token: "agent-token", RuntimeURL: up.URL, AgentDir: agent})
	if err != nil {
		t.Fatal(err)
	}
	sup.mu.Lock()
	sup.ready = true
	sup.mu.Unlock()
	return sup
}

func tarBytes(t *testing.T, parts ...any) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for i := 0; i < len(parts); i += 2 {
		hdr := parts[i].(*tar.Header)
		var body []byte
		if parts[i+1] != nil {
			body = parts[i+1].([]byte)
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestArchiveRejectsIntermediateSymlinkChmodAndWrite(t *testing.T) {
	root := t.TempDir()
	agent := filepath.Join(root, "agent")
	outside := filepath.Join(root, "sealed")
	if err := os.MkdirAll(filepath.Join(outside, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	sup := testSup(t, agent)

	// Piece 1 imports a normal local directory with mode 0777 recorded for finalization.
	piece1 := tarBytes(t,
		&tar.Header{Name: "local/dir/", Mode: 0o755, Typeflag: tar.TypeDir, Format: tar.FormatPAX}, nil,
		&tar.Header{Name: "local/dir/sub/", Mode: 0o777, Typeflag: tar.TypeDir, Format: tar.FormatPAX}, nil,
	)
	req1 := httptest.NewRequest(http.MethodPut, "/castlet/archive", bytes.NewReader(piece1))
	req1.Header.Set("X-Cast-Authorization", "Bearer agent-token")
	req1.Header.Set(archiveFinalHeader, "0")
	rec1 := httptest.NewRecorder()
	sup.ServeHTTP(rec1, req1)
	if rec1.Code != 200 {
		t.Fatalf("piece 1 failed: %d %s", rec1.Code, rec1.Body.String())
	}

	// Simulate an unprivileged process swapping intermediate local/dir with a symlink to outside.
	localDir := filepath.Join(root, ".local", "dir")
	if err := os.RemoveAll(localDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, localDir); err != nil {
		t.Fatal(err)
	}

	// Piece 2 finalizes dir modes; chmodDirUnder must reject the intermediate symlink.
	piece2 := tarBytes(t,
		&tar.Header{Name: "local/other.txt", Mode: 0o644, Size: 2, Typeflag: tar.TypeReg, Format: tar.FormatPAX}, []byte("ok"),
	)
	req2 := httptest.NewRequest(http.MethodPut, "/castlet/archive", bytes.NewReader(piece2))
	req2.Header.Set("X-Cast-Authorization", "Bearer agent-token")
	req2.Header.Set(archiveFinalHeader, "1")
	rec2 := httptest.NewRecorder()
	sup.ServeHTTP(rec2, req2)
	if rec2.Code == 200 {
		t.Fatal("final piece succeeded despite intermediate symlink swap")
	}
	info, err := os.Stat(filepath.Join(outside, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("intermediate symlink chmod escaped: outside/sub mode became %o", info.Mode().Perm())
	}

	// Direct write or symlink through local/dir/sub must also be rejected.
	writeAttempt := tarBytes(t,
		&tar.Header{Name: "local/dir/sub/pwn", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg, Format: tar.FormatPAX}, []byte("bad"),
	)
	rec3 := authed(t, sup, "PUT", "/castlet/archive", bytes.NewReader(writeAttempt))
	if rec3.Code == 200 {
		t.Fatal("write through intermediate symlink accepted")
	}
	if _, err := os.Stat(filepath.Join(outside, "sub", "pwn")); !os.IsNotExist(err) {
		t.Fatal("file written through intermediate symlink")
	}
}

func TestArchiveImportLocalDirGroupModeAndOverwriteReadOnly(t *testing.T) {
	root := t.TempDir()
	agent := filepath.Join(root, "agent")
	if err := os.MkdirAll(filepath.Join(agent, "memory"), 0o770); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(agent, "memory", "state.db")
	if err := os.WriteFile(existing, []byte("old"), 0o400); err != nil {
		t.Fatal(err)
	}
	sup := testSup(t, agent)
	blob := tarBytes(t,
		&tar.Header{Name: "memory/state.db", Mode: 0o600, Size: 3, Typeflag: tar.TypeReg, Format: tar.FormatPAX}, []byte("new"),
		&tar.Header{Name: "local/pkg/tool", Mode: 0o755, Size: 4, Typeflag: tar.TypeReg, Format: tar.FormatPAX}, []byte("bin!"),
	)
	rec := authed(t, sup, http.MethodPut, "/castlet/archive", bytes.NewReader(blob))
	if rec.Code != http.StatusOK {
		t.Fatalf("import status %d %s", rec.Code, rec.Body.String())
	}
	got, err := os.ReadFile(existing)
	if err != nil || string(got) != "new" {
		t.Fatalf("overwritten state.db = %q %v", got, err)
	}
	dirInfo, err := os.Stat(filepath.Join(root, ".local", "pkg"))
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm()&0o050 != 0o050 || dirInfo.Mode()&os.ModeSetgid == 0 {
		t.Fatalf("local/pkg mode = %v, want group r-x and setgid", dirInfo.Mode())
	}
}
