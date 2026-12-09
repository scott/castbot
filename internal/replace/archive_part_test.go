package replace

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/scott/castbot/internal/host"
)

func TestArchivePartsSplitOnCount(t *testing.T) {
	dir := t.TempDir()
	raw := fileTar(t, "workspace/a.txt", "workspace/b.txt", "workspace/c.txt")
	src := filepath.Join(dir, "src.tar")
	if err := os.WriteFile(src, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var finals []bool
	var counts []int
	err := writeArchiveParts(dir, src, 1<<30, 2, func(path string, final bool) error {
		finals = append(finals, final)
		counts = append(counts, tarMembers(t, path))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(finals) != 2 || finals[0] || !finals[1] {
		t.Fatalf("finals %v", finals)
	}
	if len(counts) != 2 || counts[0] != 2 || counts[1] != 1 {
		t.Fatalf("counts %v", counts)
	}
	matches, err := filepath.Glob(filepath.Join(dir, "archive-part-*"))
	if err != nil || len(matches) != 0 {
		t.Fatalf("parts left %v %v", matches, err)
	}
}

func TestArchivePartsKeepOneLargeFile(t *testing.T) {
	dir := t.TempDir()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	body := bytes.Repeat([]byte("a"), 1000)
	hdr := &tar.Header{Name: "local/big.bin", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg, Format: tar.FormatPAX}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "src.tar")
	if err := os.WriteFile(src, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	err := writeArchiveParts(dir, src, 100, 10, func(path string, final bool) error {
		calls++
		if !final || tarMembers(t, path) != 1 {
			t.Fatalf("call %d final %v", calls, final)
		}
		return nil
	})
	if err != nil || calls != 1 {
		t.Fatalf("calls %d %v", calls, err)
	}
}

func TestDeliverFileHashesEachPiece(t *testing.T) {
	dir := t.TempDir()
	raw := fileTar(t, "workspace/a.txt", "workspace/b.txt", "workspace/c.txt")
	path := filepath.Join(dir, "src.tar")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	oldN := archiveChunkEntries
	archiveChunkEntries = 1
	t.Cleanup(func() { archiveChunkEntries = oldN })
	calls := 0
	got, err := deliverFile(path, true, func(body io.Reader, final bool) (host.StateReceipt, error) {
		calls++
		buf, err := io.ReadAll(body)
		if err != nil {
			return host.StateReceipt{}, err
		}
		if final != (calls == 3) {
			t.Fatalf("call %d final %v", calls, final)
		}
		return host.StateReceipt{Sum: sha256.Sum256(buf), Files: 1, Memory: int64(calls), Bytes: int64(len(buf))}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 3 || got.Files != 3 || got.Memory != 6 {
		t.Fatalf("calls %d receipt %+v", calls, got)
	}
}

func TestDeliverFileSendsTheOriginalWhenWhole(t *testing.T) {
	dir := t.TempDir()
	raw := fileTar(t, "workspace/a.txt", "workspace/b.txt")
	path := filepath.Join(dir, "src.tar")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	oldN := archiveChunkEntries
	archiveChunkEntries = 1
	t.Cleanup(func() { archiveChunkEntries = oldN })
	var got []byte
	_, err := deliverFile(path, false, func(body io.Reader, final bool) (host.StateReceipt, error) {
		if !final {
			t.Fatal("split a whole archive")
		}
		var err error
		got, err = io.ReadAll(body)
		if err != nil {
			return host.StateReceipt{}, err
		}
		return host.StateReceipt{Sum: sha256.Sum256(got), Files: 2, Bytes: int64(len(got))}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatal("whole upload was repacked")
	}
}

func TestDeliverFileRejectsABadPieceSum(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "src.tar")
	if err := os.WriteFile(path, fileTar(t, "workspace/a.txt", "workspace/b.txt"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldN := archiveChunkEntries
	archiveChunkEntries = 1
	t.Cleanup(func() { archiveChunkEntries = oldN })
	calls := 0
	_, err := deliverFile(path, true, func(body io.Reader, _ bool) (host.StateReceipt, error) {
		calls++
		buf, readErr := io.ReadAll(body)
		if readErr != nil {
			return host.StateReceipt{}, readErr
		}
		if calls == 1 {
			return host.StateReceipt{Sum: sha256.Sum256(buf)}, nil
		}
		return host.StateReceipt{}, nil
	})
	var ce *classError
	if !errors.As(err, &ce) || ce.class != "copy" || ce.step != "copy" || calls != 2 {
		t.Fatalf("calls %d err %v", calls, err)
	}
}

func TestDeliverFileKeepsADiskError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "src.tar")
	if err := os.WriteFile(path, fileTar(t, "workspace/a.txt"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	_, err := deliverFile(path, true, func(body io.Reader, _ bool) (host.StateReceipt, error) {
		calls++
		io.Copy(io.Discard, body)
		return host.StateReceipt{}, host.ErrArchiveTooBig
	})
	var ce *classError
	if !errors.As(err, &ce) || ce.class != "disk" || calls != 1 {
		t.Fatalf("calls %d err %v", calls, err)
	}
}

func TestReplaceSplitsAPartialArchive(t *testing.T) {
	r := newRig(t, "running")
	oldN := archiveChunkEntries
	archiveChunkEntries = 1
	t.Cleanup(func() { archiveChunkEntries = oldN })
	raw := fileTar(t, "workspace/a.txt", "workspace/b.txt", "workspace/c.txt")
	gate := &partHost{Fake: r.fake, partial: true, raw: raw}
	res, err := Run(context.Background(), r.st, gate, r.opt(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if res.Files != 3 || len(gate.finals) != 3 || gate.finals[0] || gate.finals[1] || !gate.finals[2] {
		t.Fatalf("files %d finals %v", res.Files, gate.finals)
	}
	if _, ok := r.fake.Machines["vm-old"]; ok {
		t.Fatal("old machine was kept")
	}
}

func TestReplaceKeepsOneUploadWithoutPartial(t *testing.T) {
	r := newRig(t, "running")
	oldN := archiveChunkEntries
	archiveChunkEntries = 1
	t.Cleanup(func() { archiveChunkEntries = oldN })
	raw := fileTar(t, "workspace/a.txt", "workspace/b.txt", "workspace/c.txt")
	gate := &partHost{Fake: r.fake, partial: false, raw: raw}
	res, err := Run(context.Background(), r.st, gate, r.opt(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if res.Files != 3 || len(gate.bodies) != 1 || !gate.finals[0] || !bytes.Equal(gate.bodies[0], raw) {
		t.Fatalf("files %d finals %v parts %d", res.Files, gate.finals, len(gate.bodies))
	}
}

type partHost struct {
	*host.Fake
	partial bool
	raw     []byte
	finals  []bool
	bodies  [][]byte
}

func (p *partHost) ExportArchive(context.Context, string, string) (io.ReadCloser, bool, error) {
	return io.NopCloser(bytes.NewReader(emptyArchive())), p.partial, nil
}

func (p *partHost) ExportState(context.Context, string, string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(p.raw)), nil
}

func (p *partHost) PutArchive(_ context.Context, _, _ string, body io.Reader, _ int64, final bool) (host.StateReceipt, error) {
	buf, err := io.ReadAll(body)
	if err != nil {
		return host.StateReceipt{}, err
	}
	p.finals = append(p.finals, final)
	p.bodies = append(p.bodies, buf)
	return host.StateReceipt{Sum: sha256.Sum256(buf), Files: tarFiles(buf), Bytes: int64(len(buf))}, nil
}

func (p *partHost) ImportState(ctx context.Context, endpoint, token string, body io.Reader, limit int64) (host.StateReceipt, error) {
	return p.PutArchive(ctx, endpoint, token, body, limit, true)
}

func fileTar(t *testing.T, names ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, name := range names {
		body := []byte("x")
		hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg, Format: tar.FormatPAX}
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

func tarMembers(t *testing.T, path string) int {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	return countMembers(t, f)
}

func tarFiles(raw []byte) int {
	n := 0
	tr := tar.NewReader(bytes.NewReader(raw))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return n
		}
		if err != nil {
			return 0
		}
		if hdr.Typeflag == tar.TypeReg && len(hdr.Name) > len("workspace/") {
			n++
		}
	}
}

func countMembers(t *testing.T, r io.Reader) int {
	t.Helper()
	tr := tar.NewReader(r)
	n := 0
	for {
		if _, err := tr.Next(); err == io.EOF {
			return n
		} else if err != nil {
			t.Fatal(err)
		}
		n++
	}
}
