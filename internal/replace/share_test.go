package replace

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/scott/castbot/internal/host"
)

func TestReadFailureNamesAGuestPath(t *testing.T) {
	if got := ReadFailure("memory/notes.md"); got != "Could not read memory/notes.md." {
		t.Fatal(got)
	}
	if got := ReadFailure("workspace/data/catalog.json"); got != "Could not read workspace/data/catalog.json." {
		t.Fatal(got)
	}
	if got := ReadFailure("local/bin/tool"); got != "Could not read local/bin/tool." {
		t.Fatal(got)
	}
	for _, bad := range []string{"", "notes.md", "memory/../notes.md", "memory//notes.md", "secret/notes.md", "memory/notes.md\n", strings.Repeat("m", 181)} {
		if got := ReadFailure(bad); got != Reason("copy") {
			t.Fatalf("%q -> %q", bad, got)
		}
	}
}

func TestPreferCopyKeepsTheFirstPath(t *testing.T) {
	first := &classError{step: "copy", class: "copy", detail: "Could not read memory/notes.md."}
	second := &classError{step: "copy", class: "copy"}
	got := preferCopy(first, second)
	var ce *classError
	if !errors.As(got, &ce) || ce.detail != first.detail || ce.class != "copy" {
		t.Fatalf("%+v", got)
	}
	disk := &classError{step: "copy", class: "disk"}
	got = preferCopy(first, disk)
	if !errors.As(got, &ce) || ce.class != "disk" || ce.detail != "" {
		t.Fatalf("%+v", got)
	}
}

func TestShareReadRetriesOneUnreadableCopy(t *testing.T) {
	r := newRig(t, "running")
	ctx := context.Background()
	gate := &shareHost{Fake: r.fake}
	if _, err := Run(ctx, r.st, gate, r.opt(t.TempDir())); err != nil {
		t.Fatal(err)
	}
	if gate.shares != 1 || gate.shareID != "vm-old" || gate.oldN != 2 {
		t.Fatalf("shares %d id %s exports %d", gate.shares, gate.shareID, gate.oldN)
	}
	if _, ok := r.fake.Machines["vm-old"]; ok {
		t.Fatal("old machine was kept")
	}
}

func TestShareReadFailureKeepsThePath(t *testing.T) {
	r := newRig(t, "running")
	ctx := context.Background()
	gate := &shareHost{Fake: r.fake, shareErr: errors.New("share read")}
	_, err := Run(ctx, r.st, gate, r.opt(t.TempDir()))
	var kept *Kept
	if !errors.As(err, &kept) || kept.Line != "Could not read memory/notes.md." {
		t.Fatal(err)
	}
	if gate.shares != 1 || gate.oldN != 1 {
		t.Fatalf("shares %d exports %d", gate.shares, gate.oldN)
	}
	row, err := r.st.LatestReplacement(ctx, r.user.ID, r.agent.ID)
	if err != nil || row.Detail != kept.Line || row.Class != "copy" {
		t.Fatalf("%q %q %v", row.Detail, row.Class, err)
	}
	if _, ok := r.fake.Machines["vm-old"]; !ok {
		t.Fatal("old machine was deleted")
	}
}

func TestDiskCopyDoesNotShareRead(t *testing.T) {
	r := newRig(t, "running")
	ctx := context.Background()
	gate := &diskHost{Fake: r.fake}
	opt := r.opt(t.TempDir())
	opt.ArchiveLimit = 8
	_, err := Run(ctx, r.st, gate, opt)
	var kept *Kept
	if !errors.As(err, &kept) || kept.Line != Reason("disk") {
		t.Fatal(err)
	}
	if gate.shares != 0 {
		t.Fatalf("shares %d", gate.shares)
	}
}

type shareHost struct {
	*host.Fake
	oldN     int
	shares   int
	shareID  string
	shareErr error
}

func (s *shareHost) ExportState(_ context.Context, endpoint, _ string) (io.ReadCloser, error) {
	if endpoint == "https://old.example" {
		s.oldN++
		if s.oldN == 1 {
			return nil, &host.Unreadable{Path: "memory/notes.md"}
		}
	}
	return io.NopCloser(bytes.NewReader(emptyArchive())), nil
}

func (s *shareHost) ImportState(_ context.Context, _, _ string, body io.Reader, _ int64) (host.StateReceipt, error) {
	sum := sha256.New()
	n, err := io.Copy(sum, body)
	if err != nil {
		return host.StateReceipt{}, err
	}
	var out [32]byte
	copy(out[:], sum.Sum(nil))
	return host.StateReceipt{Sum: out, Bytes: n}, nil
}

func (s *shareHost) ShareGuestRead(_ context.Context, id string) error {
	s.shares++
	s.shareID = id
	return s.shareErr
}

type diskHost struct {
	*host.Fake
	shares int
}

func (d *diskHost) ExportState(context.Context, string, string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("x"), 64))), nil
}

func (d *diskHost) ImportState(_ context.Context, _, _ string, body io.Reader, _ int64) (host.StateReceipt, error) {
	if _, err := io.Copy(io.Discard, body); err != nil {
		return host.StateReceipt{}, err
	}
	return host.StateReceipt{}, nil
}

func (d *diskHost) ShareGuestRead(context.Context, string) error {
	d.shares++
	return nil
}

func emptyArchive() []byte {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.Close()
	return buf.Bytes()
}
