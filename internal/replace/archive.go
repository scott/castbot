package replace

import (
	"archive/tar"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/store"
)

// errUseFiles tells Run to keep the per-file copy. The new guest has no archive.
var errUseFiles = errors.New("use file copy")

func (r *runner) copyState(c host.StateCopier) error {
	if err := r.step("read_old"); err != nil {
		return err
	}
	var parts host.PartialCopier
	var probe io.ReadCloser
	var partial bool
	var err error
	if p, ok := c.(host.PartialCopier); ok {
		probe, partial, err = p.ExportArchive(r.ctx, r.row.NewEndpoint, r.token)
		parts = p
	} else {
		probe, err = c.ExportState(r.ctx, r.row.NewEndpoint, r.token)
	}
	if errors.Is(err, host.ErrNoArchive) {
		return errUseFiles
	}
	if err != nil || probe == nil {
		return &classError{step: "copy", class: "copy"}
	}
	_, _ = io.Copy(io.Discard, probe)
	probe.Close()
	if r.vm.State == "paused" {
		started := time.Now()
		_ = r.st.AddVMEvent(r.ctx, r.opt.UserID, r.opt.AgentID, store.EventWakeRequested, 0)
		if _, err := r.h.Wake(r.ctx, r.vm.MicroVMID); err != nil {
			return &classError{step: "read_old", class: "read_old"}
		}
		_ = r.st.AddVMEvent(r.ctx, r.opt.UserID, r.opt.AgentID, store.EventWakeRunning, time.Since(started))
		r.res.Woke = true
		r.row.Woke = true
	}
	oldEndpoint, oldToken, err := r.st.VMCredentials(r.ctx, r.opt.UserID, r.opt.AgentID)
	if err != nil || oldEndpoint == "" || oldToken == "" {
		return &classError{step: "read_old", class: "read_old"}
	}
	r.pullJournal(oldEndpoint, oldToken)
	if err := r.halt("read_old"); err != nil {
		return err
	}
	if err := r.step("copy"); err != nil {
		return err
	}
	limit := r.opt.ArchiveLimit
	if limit <= 0 {
		limit = host.DefaultDisk
	}
	err = r.transfer(c, parts, oldEndpoint, oldToken, limit, partial)
	if err != nil {
		if copyMiss(err) && r.shareGuest() == nil {
			again := r.transfer(c, parts, oldEndpoint, oldToken, limit, partial)
			if again != nil {
				return preferCopy(err, again)
			}
		} else {
			return err
		}
	}
	if err := r.h.Reload(r.ctx, r.row.NewEndpoint, r.token); err != nil {
		return &classError{step: "copy", class: "copy"}
	}
	if err := r.halt("copy"); err != nil {
		return err
	}
	if err := r.step("verify"); err != nil {
		return err
	}
	if _, err := r.healthy(r.row.NewEndpoint, r.token); err != nil {
		return &classError{step: "verify", class: "verify"}
	}
	if err := r.halt("verify"); err != nil {
		return err
	}
	return nil
}

// archiveEntryOverhead is the tar header cost counted toward a piece.
// archiveChunkBytes and archiveChunkEntries keep one upload short enough
// that the edge does not cut it off. A single larger file is sent alone.
const archiveEntryOverhead = 512

var (
	archiveChunkBytes   int64 = 32 << 20
	archiveChunkEntries       = 1000
)

// transfer copies one archive onto the new guest. A disk overflow is not a copy miss.
// The export is stored in a temp file so the old guest's request stays short,
// then uploaded in pieces when the new guest can defer directory modes.
// The temp file is removed on every return. It is not logged.
func (r *runner) transfer(c host.StateCopier, parts host.PartialCopier, endpoint, token string, limit int64, partial bool) error {
	src, bridged, err := r.openState(c, endpoint, token)
	if err != nil {
		var unread *host.Unreadable
		if errors.As(err, &unread) {
			return &classError{step: "copy", class: "copy", detail: ReadFailure(unread.Path)}
		}
		return err
	}
	path, _, _, werr := writeLimit(r.opt.DataDir, "archive-", src, limit)
	src.Close()
	bridgeErr := bridged()
	if errors.Is(werr, errCap) {
		return &classError{step: "copy", class: "disk"}
	}
	if werr != nil || bridgeErr != nil || path == "" {
		return &classError{step: "copy", class: "copy"}
	}
	defer os.Remove(path)
	if partial && parts == nil {
		partial = false
	}
	got, err := deliverFile(path, partial, func(body io.Reader, final bool) (host.StateReceipt, error) {
		if parts != nil {
			return parts.PutArchive(r.ctx, r.row.NewEndpoint, r.token, body, limit, final)
		}
		return c.ImportState(r.ctx, r.row.NewEndpoint, r.token, body, limit)
	})
	if err != nil {
		return err
	}
	r.res.Files = got.Files
	r.res.MemoryBytes = got.Memory
	_ = r.st.NoteReplacementCopy(r.ctx, r.opt.UserID, r.row.ID, r.res.Woke, got.Memory, got.Files, got.Files, got.Bytes)
	return nil
}

func deliverFile(path string, partial bool, put func(io.Reader, bool) (host.StateReceipt, error)) (host.StateReceipt, error) {
	var total host.StateReceipt
	send := func(name string, final bool) error {
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		sum := sha256.New()
		got, err := put(io.TeeReader(f, sum), final)
		if errors.Is(err, host.ErrArchiveTooBig) {
			return &classError{step: "copy", class: "disk"}
		}
		if err != nil {
			return &classError{step: "copy", class: "copy"}
		}
		var sent [32]byte
		copy(sent[:], sum.Sum(nil))
		if subtle.ConstantTimeCompare(sent[:], got.Sum[:]) != 1 {
			return &classError{step: "copy", class: "copy"}
		}
		total.Files += got.Files
		total.Memory += got.Memory
		total.Bytes += got.Bytes
		return nil
	}
	var err error
	if partial {
		err = writeArchiveParts(filepath.Dir(path), path, archiveChunkBytes, archiveChunkEntries, send)
	} else {
		err = send(path, true)
	}
	if err != nil {
		var ce *classError
		if errors.As(err, &ce) {
			return host.StateReceipt{}, err
		}
		return host.StateReceipt{}, &classError{step: "copy", class: "copy"}
	}
	return total, nil
}

// writeArchiveParts reads one tar and calls send with each piece.
// The last call is final. A piece is a complete tar.
func writeArchiveParts(dir, src string, maxBytes int64, maxEntries int, send func(path string, final bool) error) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tr := tar.NewReader(in)
	part, err := os.CreateTemp(dir, "archive-part-")
	if err != nil {
		return err
	}
	defer os.Remove(part.Name())
	defer part.Close()
	if err := part.Chmod(0o600); err != nil {
		return err
	}
	tw := tar.NewWriter(part)
	entries := 0
	var written int64
	started := false
	flush := func(final bool) error {
		if !started && !final {
			return nil
		}
		if err := tw.Close(); err != nil {
			return err
		}
		if err := send(part.Name(), final); err != nil {
			return err
		}
		if final {
			return nil
		}
		if err := part.Truncate(0); err != nil {
			return err
		}
		if _, err := part.Seek(0, io.SeekStart); err != nil {
			return err
		}
		tw = tar.NewWriter(part)
		entries = 0
		written = 0
		started = false
		return nil
	}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return flush(true)
		}
		if err != nil {
			return err
		}
		if hdr.Size < 0 {
			return errBadEntry
		}
		need := hdr.Size + archiveEntryOverhead
		if started && ((maxEntries > 0 && entries >= maxEntries) || (maxBytes > 0 && written > 0 && written+need > maxBytes)) {
			if err := flush(false); err != nil {
				return err
			}
		}
		flag := hdr.Typeflag
		if flag == 0 || flag == tar.TypeRegA {
			flag = tar.TypeReg
		}
		regular := flag == tar.TypeReg
		size := hdr.Size
		if !regular {
			size = 0
		}
		out := &tar.Header{
			Name:     hdr.Name,
			Mode:     hdr.Mode,
			Size:     size,
			ModTime:  hdr.ModTime,
			Typeflag: flag,
			Linkname: hdr.Linkname,
			Format:   tar.FormatPAX,
		}
		if err := tw.WriteHeader(out); err != nil {
			return err
		}
		if hdr.Size > 0 {
			dst := io.Writer(io.Discard)
			if regular {
				dst = tw
			}
			if _, err := io.CopyN(dst, tr, hdr.Size); err != nil {
				return err
			}
		}
		entries++
		written += need
		started = true
	}
}

func copyMiss(err error) bool {
	var ce *classError
	return errors.As(err, &ce) && ce.class == "copy" && ce.step == "copy"
}

// preferCopy keeps a read failure from the first copy when the retry fails
// the same way and does not name a path.
func preferCopy(first, second error) error {
	var a, b *classError
	if !errors.As(second, &b) {
		return second
	}
	if b.class == "copy" && b.detail == "" && errors.As(first, &a) {
		b.detail = a.detail
	}
	return b
}

// ReadFailure is the sentence stored when one archive path cannot be read.
// A path that is not a guest file falls back to the generic copy line.
func ReadFailure(path string) string {
	if !archivePath(path) {
		return Reason("copy")
	}
	return "Could not read " + path + "."
}

func archivePath(path string) bool {
	if path == "" || len(path) > 180 || strings.ContainsAny(path, "\r\n\x00") {
		return false
	}
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		return false
	}
	switch parts[0] {
	case "memory", "workspace", "local":
	default:
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// openState returns the old guest's archive, or a tar built from its file API.
// The func reports the bridge error after the reader is closed.
// An unreadable path is returned as *host.Unreadable.
func (r *runner) openState(c host.StateCopier, endpoint, token string) (io.ReadCloser, func() error, error) {
	body, err := c.ExportState(r.ctx, endpoint, token)
	if err == nil && body != nil {
		return body, func() error { return nil }, nil
	}
	var unread *host.Unreadable
	if errors.As(err, &unread) {
		return nil, nil, unread
	}
	if err != nil && !errors.Is(err, host.ErrNoArchive) {
		return nil, nil, &classError{step: "read_old", class: "read_old"}
	}
	pr, pw := io.Pipe()
	errc := make(chan error, 1)
	go func() {
		errc <- r.writeBridge(pw, endpoint, token)
		pw.Close()
	}()
	return pr, func() error { return <-errc }, nil
}

func (r *runner) writeBridge(w io.Writer, endpoint, token string) error {
	tw := tar.NewWriter(w)
	mem, err := r.h.ExportMemory(r.ctx, endpoint, token)
	if err != nil {
		_ = tw.Close()
		return err
	}
	err = repackMemory(tw, mem)
	mem.Close()
	if err != nil {
		_ = tw.Close()
		return err
	}
	listed, err := r.h.ListWorkspace(r.ctx, endpoint, token)
	if err != nil {
		_ = tw.Close()
		return err
	}
	for _, item := range listed {
		if !oneName(item.Name) || item.Size < 0 {
			_ = tw.Close()
			return errBadEntry
		}
		body, err := r.h.ReadWorkspace(r.ctx, endpoint, token, item.Name)
		if err != nil {
			_ = tw.Close()
			return err
		}
		hdr := &tar.Header{
			Name:     "workspace/" + item.Name,
			Mode:     0o644,
			Size:     item.Size,
			Typeflag: tar.TypeReg,
			Format:   tar.FormatPAX,
			ModTime:  time.Unix(0, 0).UTC(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			body.Close()
			_ = tw.Close()
			return err
		}
		n, err := io.Copy(tw, body)
		body.Close()
		if err != nil || n != item.Size {
			_ = tw.Close()
			if err == nil {
				err = io.ErrUnexpectedEOF
			}
			return err
		}
	}
	return tw.Close()
}

func repackMemory(tw *tar.Writer, r io.Reader) error {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA && hdr.Typeflag != 0 {
			continue
		}
		name := hdr.Name
		if !oneName(name) || hdr.Size < 0 {
			return errBadEntry
		}
		out := &tar.Header{
			Name:     "memory/" + name,
			Mode:     0o644,
			Size:     hdr.Size,
			Typeflag: tar.TypeReg,
			Format:   tar.FormatPAX,
			ModTime:  time.Unix(0, 0).UTC(),
		}
		if err := tw.WriteHeader(out); err != nil {
			return err
		}
		if _, err := io.CopyN(tw, tr, hdr.Size); err != nil {
			return err
		}
	}
}

var errBadEntry = errors.New("bad archive entry")
