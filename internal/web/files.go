package web

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/md"
	"github.com/scott/castbot/internal/store"
)

const (
	// fileCap matches castlet. Files can be up to 32 MB.
	fileCap = 32 << 20
	// previewCap is the largest text preview. Larger files are not inlined.
	previewCap = 256 << 10
	// archiveCap is the most bytes packed into one folder archive.
	archiveCap = 64 << 20
	// uploadQuota is 2 GB of uploads per workspace.
	uploadQuota = 2 * 1024 * 1024 * 1024
	// lowDiskFree refuses every upload while the data volume is under 2 GB free.
	lowDiskFree = 2 * 1024 * 1024 * 1024

	lowSpaceLead = "The server is low on space."
	lowSpaceRest = "Upload is paused."
	lowSpaceCopy = lowSpaceLead + " " + lowSpaceRest
	tooLargeCopy = "Too large. Files can be up to 32 MB. Split it or share a link in the chat instead."
	quotaCopy    = "This workspace has reached its 2 GB upload limit."
	nameFullCopy = "That file name is already used. Rename it and try again."
	previewNote  = "Text files up to 256 KB preview here as plain text. Nothing in a file runs in castbot."
)

func isUploadPost(path string) bool {
	rest, ok := strings.CutPrefix(path, "/agents/")
	if !ok {
		return false
	}
	_, action, ok := strings.Cut(rest, "/")
	return ok && action == "uploads"
}

// SetDiskFree replaces the free-space check. Tests use it. Nil restores the host check.
func (s *Server) SetDiskFree(fn func(string) (uint64, error)) {
	s.fileMu.Lock()
	s.diskFreeFn = fn
	s.fileMu.Unlock()
}

// SetUploadHold pauses an upload after it takes the per-session slot.
// Tests use it to prove a second file waits.
func (s *Server) SetUploadHold(ch <-chan struct{}) {
	s.fileMu.Lock()
	s.uploadHold = ch
	s.fileMu.Unlock()
}

// UploadLog is the acquire and finish order of uploads. Tests use it.
func (s *Server) UploadLog() []string {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	return append([]string(nil), s.uploadLog...)
}

const maxUploadLogEntries = 64

func (s *Server) noteUpload(phase, name string) {
	s.fileMu.Lock()
	s.uploadLog = append(s.uploadLog, phase+" "+name)
	if len(s.uploadLog) > maxUploadLogEntries {
		s.uploadLog = append([]string(nil), s.uploadLog[len(s.uploadLog)-maxUploadLogEntries:]...)
	}
	s.fileMu.Unlock()
}

func (s *Server) diskFree(path string) (uint64, error) {
	s.fileMu.Lock()
	fn := s.diskFreeFn
	s.fileMu.Unlock()
	if fn != nil {
		return fn(path)
	}
	return statFree(path)
}

func statFree(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

func (s *Server) dataDirPath() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dataDir
}

func (s *Server) diskLow() bool {
	dir := s.dataDirPath()
	if dir == "" {
		return true
	}
	free, err := s.diskFree(dir)
	if err != nil {
		return true
	}
	return free < lowDiskFree
}

func (s *Server) acquireUpload(ctxDone <-chan struct{}, key string) (func(), bool) {
	s.fileMu.Lock()
	if s.uploadSlot == nil {
		s.uploadSlot = map[string]chan struct{}{}
	}
	ch := s.uploadSlot[key]
	if ch == nil {
		ch = make(chan struct{}, 1)
		s.uploadSlot[key] = ch
	}
	s.fileMu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, true
	case <-ctxDone:
		return nil, false
	}
}

func (s *Server) postUpload(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	name, ok := cleanUploadName(r.Header.Get("X-File-Name"))
	if !ok {
		writeText(w, http.StatusBadRequest, "Bad request\n")
		return
	}
	// Quota and free disk are decided before any byte is stored.
	if s.diskLow() {
		writeText(w, http.StatusConflict, lowSpaceCopy+"\n")
		return
	}
	if r.ContentLength < 0 {
		writeText(w, http.StatusBadRequest, "Bad request\n")
		return
	}
	if r.ContentLength > fileCap {
		writeText(w, http.StatusRequestEntityTooLarge, tooLargeCopy+"\n")
		return
	}
	usage, err := s.store.UploadUsage(r.Context(), user.ID, agent.WorkspaceID)
	if err != nil {
		writeText(w, http.StatusInternalServerError, "Error\n")
		return
	}
	if usage+r.ContentLength > uploadQuota {
		writeText(w, http.StatusConflict, quotaCopy+"\n")
		return
	}
	release, ok := s.acquireUpload(r.Context().Done(), sess.ID)
	if !ok {
		writeText(w, http.StatusBadRequest, stoppedCopy(0, r.ContentLength)+"\n")
		return
	}
	s.noteUpload("acquired", name)
	s.fileMu.Lock()
	hold := s.uploadHold
	s.fileMu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			release()
			writeText(w, http.StatusBadRequest, stoppedCopy(0, r.ContentLength)+"\n")
			return
		}
	}
	defer release()

	dir := s.dataDirPath()
	if dir == "" {
		writeText(w, http.StatusInternalServerError, "Error\n")
		return
	}
	blobDir := filepath.Join(dir, "files")
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		writeText(w, http.StatusInternalServerError, "Error\n")
		return
	}
	tmp, err := os.CreateTemp(blobDir, ".part-*")
	if err != nil {
		writeText(w, http.StatusInternalServerError, "Error\n")
		return
	}
	tmpName := tmp.Name()
	kept := false
	defer func() {
		tmp.Close()
		if !kept {
			os.Remove(tmpName)
		}
	}()

	sum := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, sum), io.LimitReader(r.Body, fileCap+1))
	if copyErr != nil || n != r.ContentLength {
		writeText(w, http.StatusBadRequest, stoppedCopy(n, r.ContentLength)+"\n")
		return
	}
	if n > fileCap {
		writeText(w, http.StatusRequestEntityTooLarge, tooLargeCopy+"\n")
		return
	}
	if usage+n > uploadQuota {
		writeText(w, http.StatusConflict, quotaCopy+"\n")
		return
	}
	if err := tmp.Close(); err != nil {
		writeText(w, http.StatusInternalServerError, "Error\n")
		return
	}
	digest := hex.EncodeToString(sum.Sum(nil))
	dest := filepath.Join(blobDir, digest)
	if _, err := os.Stat(dest); err == nil {
		os.Remove(tmpName)
	} else if err := os.Rename(tmpName, dest); err != nil {
		writeText(w, http.StatusInternalServerError, "Error\n")
		return
	}
	kept = true

	unlock := s.lockNames(agent.ID)
	defer unlock()
	taken, err := s.store.UploadNames(r.Context(), user.ID, agent.ID)
	if err != nil {
		writeText(w, http.StatusInternalServerError, "Error\n")
		return
	}
	final, ok := nextUploadName(taken, name)
	if !ok {
		writeText(w, http.StatusConflict, nameFullCopy+"\n")
		return
	}
	guestPath := "uploads/" + final
	if !safeGuestPath(guestPath) {
		writeText(w, http.StatusBadRequest, "Bad request\n")
		return
	}
	status := "held"
	if !s.replacing(r.Context(), user.ID, agent.ID) {
		if s.writeUpload(r, user.ID, agent.ID, guestPath, dest) {
			status = "copied"
		}
	}
	row, err := s.store.InsertUpload(r.Context(), user.ID, agent.ID, r.Header.Get("X-Thread-ID"), final, mimeByName(final), digest, "workspace/"+guestPath, status, n)
	if err != nil {
		writeText(w, http.StatusInternalServerError, "Error\n")
		return
	}
	s.noteUpload("end", final)
	note := "Copied to workspace/uploads. " + agent.Name + " is told the path in your next message."
	if status != "copied" {
		note = "Saved in castbot. Copied into the machine when " + agent.Name + " wakes."
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"id": row.ID, "name": final, "path": row.Path, "status": status,
		"line": pathLine(agent.Name, final), "note": note,
	})
}

// writeUpload copies a stored blob into a running guest. It does not wake.
func (s *Server) writeUpload(r *http.Request, userID, agentID, guestPath, blob string) bool {
	vm, err := s.store.LiveVM(r.Context(), userID, agentID)
	if err != nil || vm.State != "running" || vm.MicroVMID == "" || vm.MicroVMID == "pending" {
		return false
	}
	var h host.AgentHost
	if vm.HostKind != "" {
		h, _, _ = s.hostConfigFor(vm.HostKind)
	} else {
		h, _, _ = s.hostConfigForAgentID(r.Context(), userID, agentID)
	}
	if h == nil {
		return false
	}
	endpoint, token, err := s.store.VMCredentials(r.Context(), userID, agentID)
	if err != nil || endpoint == "" || token == "" {
		return false
	}
	f, err := os.Open(blob)
	if err != nil {
		return false
	}
	defer f.Close()
	return h.WriteWorkspace(r.Context(), endpoint, token, guestPath, f) == nil
}

func (s *Server) copyHeldUploads(ctx context.Context, userID, agentID string) {
	if s.replacing(ctx, userID, agentID) {
		return
	}
	vm, err := s.store.LiveVM(ctx, userID, agentID)
	if err != nil || vm.State != "running" || vm.MicroVMID == "" || vm.MicroVMID == "pending" {
		return
	}
	var h host.AgentHost
	if vm.HostKind != "" {
		h, _, _ = s.hostConfigFor(vm.HostKind)
	} else {
		h, _, _ = s.hostConfigForAgentID(ctx, userID, agentID)
	}
	if h == nil {
		return
	}
	endpoint, token, err := s.store.VMCredentials(ctx, userID, agentID)
	if err != nil || endpoint == "" || token == "" {
		return
	}
	held, err := s.store.ListHeldUploads(ctx, userID, agentID)
	if err != nil {
		return
	}
	for _, row := range held {
		guestPath := "uploads/" + row.Name
		if !safeGuestPath(guestPath) {
			continue
		}
		blob, ok := s.blobPath(row.SHA256)
		if !ok {
			continue
		}
		f, err := os.Open(blob)
		if err != nil {
			continue
		}
		err = h.WriteWorkspace(ctx, endpoint, token, guestPath, f)
		f.Close()
		if err != nil {
			continue
		}
		_ = s.store.MarkUploadStatus(ctx, userID, row.ID, "copied")
	}
}

func (s *Server) blobPath(sum string) (string, bool) {
	if !validSHA(sum) {
		return "", false
	}
	dir := s.dataDirPath()
	if dir == "" {
		return "", false
	}
	return filepath.Join(dir, "files", sum), true
}

func (s *Server) downloadFile(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	if row, err := s.store.GetFile(r.Context(), user.ID, r.PathValue("fileID")); err == nil {
		if row.AgentID != agent.ID || row.Source != "upload" {
			writeText(w, http.StatusNotFound, "Not found\n")
			return
		}
		s.streamBlob(w, row.Name, row.SHA256)
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		writeText(w, http.StatusInternalServerError, "Error\n")
		return
	}
	cached, err := s.store.GetCached(r.Context(), user.ID, r.PathValue("fileID"))
	if s.missing(w, err) {
		return
	}
	if cached.AgentID != agent.ID {
		writeText(w, http.StatusNotFound, "Not found\n")
		return
	}
	if s.replacing(r.Context(), user.ID, agent.ID) {
		writeText(w, http.StatusConflict, replaceSentence+"\n")
		return
	}
	rc, err := s.openWorkspace(r, user.ID, agent.ID, cached.Name)
	if err != nil {
		if errors.Is(err, errReplace) {
			writeText(w, http.StatusConflict, replaceSentence+"\n")
			return
		}
		writeText(w, http.StatusBadGateway, "The machine is paused.\n")
		return
	}
	defer rc.Close()
	s.streamOut(w, filepath.Base(cached.Name), rc)
}

func (s *Server) previewFile(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	renderMD := r.URL.Query().Get("format") == "html"
	name, buf, readErr := s.readFileBody(r, user.ID, agent, r.PathValue("fileID"))
	if readErr != nil {
		switch {
		case errors.Is(readErr, errPreviewUnsupported):
			writeText(w, http.StatusUnsupportedMediaType, previewNote+"\n")
		case errors.Is(readErr, errPreviewPaused):
			writeText(w, http.StatusConflict, "The machine is paused.\n")
		case errors.Is(readErr, store.ErrNotFound):
			writeText(w, http.StatusNotFound, "Not found\n")
		default:
			writeText(w, http.StatusBadGateway, "The machine is paused.\n")
		}
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("Cache-Control", "no-store")
	if renderMD {
		if !strings.EqualFold(filepath.Ext(name), ".md") {
			writeText(w, http.StatusUnsupportedMediaType, previewNote+"\n")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<div class="md">` + md.Render(string(buf)) + `</div>`))
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf)
}

var (
	errPreviewUnsupported = errors.New("preview unsupported")
	errPreviewPaused      = errors.New("preview paused")
)

func (s *Server) readFileBody(r *http.Request, userID string, agent store.Agent, fileID string) (string, []byte, error) {
	if row, err := s.store.GetFile(r.Context(), userID, fileID); err == nil {
		if row.AgentID != agent.ID {
			return "", nil, store.ErrNotFound
		}
		if !previewKind(row.Name) || row.Size > previewCap {
			return "", nil, errPreviewUnsupported
		}
		blob, ok := s.blobPath(row.SHA256)
		if !ok {
			return "", nil, store.ErrNotFound
		}
		f, err := os.Open(blob)
		if err != nil {
			return "", nil, store.ErrNotFound
		}
		defer f.Close()
		buf, err := io.ReadAll(io.LimitReader(f, previewCap+1))
		if err != nil || int64(len(buf)) > previewCap || !textBytes(buf) {
			return "", nil, errPreviewUnsupported
		}
		return row.Name, buf, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", nil, err
	}
	cached, err := s.store.GetCached(r.Context(), userID, fileID)
	if err != nil {
		return "", nil, err
	}
	if cached.AgentID != agent.ID || !previewKind(cached.Name) || cached.Size > previewCap {
		return "", nil, errPreviewUnsupported
	}
	if s.workspacePaused(r, userID, agent.ID) || s.replacing(r.Context(), userID, agent.ID) {
		return "", nil, errPreviewPaused
	}
	rc, err := s.openWorkspace(r, userID, agent.ID, cached.Name)
	if err != nil {
		return "", nil, err
	}
	defer rc.Close()
	buf, err := io.ReadAll(io.LimitReader(rc, previewCap+1))
	if err != nil || int64(len(buf)) > previewCap || !textBytes(buf) {
		return "", nil, errPreviewUnsupported
	}
	return cached.Name, buf, nil
}

func (s *Server) downloadArchive(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	if r.URL.Query().Get("view") == "uploads" {
		s.streamUploadsArchive(w, r, user.ID, agent)
		return
	}
	prefix := strings.Trim(strings.TrimSpace(r.URL.Query().Get("prefix")), "/")
	if prefix != "" && !archivePrefixOK(prefix) {
		writeText(w, http.StatusBadRequest, "Bad request\n")
		return
	}
	if s.replacing(r.Context(), user.ID, agent.ID) {
		writeText(w, http.StatusConflict, replaceSentence+"\n")
		return
	}
	cached, err := s.store.ListCached(r.Context(), user.ID, agent.ID)
	if err != nil {
		writeText(w, http.StatusInternalServerError, "Error\n")
		return
	}
	var names []archiveEntry
	for _, row := range cached {
		if strings.HasPrefix(row.Name, "uploads/") {
			continue
		}
		zipPath := ""
		if prefix == "" {
			zipPath = row.Name
		} else if strings.HasPrefix(row.Name, prefix+"/") {
			zipPath = strings.TrimPrefix(row.Name, prefix+"/")
		} else {
			continue
		}
		if zipPath == "" {
			continue
		}
		names = append(names, archiveEntry{name: row.Name, zipPath: zipPath, id: row.ID})
	}
	sortArchiveNames(names)
	if len(names) == 0 {
		writeText(w, http.StatusNotFound, "Not found\n")
		return
	}
	label := "workspace"
	if prefix != "" {
		label = strings.ReplaceAll(prefix, "/", "-")
	}
	s.streamWorkspaceArchive(w, r, user.ID, agent.ID, label, names)
}

type archiveEntry struct {
	name    string
	zipPath string
	id      string
}

func sortArchiveNames(rows []archiveEntry) {
	for i := 0; i < len(rows); i++ {
		for j := i + 1; j < len(rows); j++ {
			if rows[j].name < rows[i].name {
				rows[i], rows[j] = rows[j], rows[i]
			}
		}
	}
}

func archivePrefixOK(prefix string) bool {
	if prefix == "" {
		return true
	}
	return safeGuestPath(prefix) && !strings.Contains(prefix, "..")
}

func (s *Server) streamUploadsArchive(w http.ResponseWriter, r *http.Request, userID string, agent store.Agent) {
	rows, err := s.store.ListUploads(r.Context(), userID, agent.ID)
	if err != nil {
		writeText(w, http.StatusInternalServerError, "Error\n")
		return
	}
	var items []archiveEntry
	for _, row := range rows {
		if row.Status == "held" {
			continue
		}
		items = append(items, archiveEntry{name: row.Name, zipPath: row.Name, id: row.ID})
	}
	if len(items) == 0 {
		writeText(w, http.StatusNotFound, "Not found\n")
		return
	}
	sortArchiveNames(items)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", attachmentDisposition("uploads.zip"))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	zw := zip.NewWriter(w)
	defer zw.Close()
	var total int64
	for _, item := range items {
		row, err := s.store.GetFile(r.Context(), userID, item.id)
		if err != nil || row.AgentID != agent.ID || row.Source != "upload" {
			continue
		}
		blob, ok := s.blobPath(row.SHA256)
		if !ok {
			continue
		}
		f, err := os.Open(blob)
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, fileCap+1))
		f.Close()
		if err != nil || int64(len(data)) > fileCap {
			continue
		}
		if total+int64(len(data)) > archiveCap {
			break
		}
		wr, err := zw.Create(item.zipPath)
		if err != nil {
			continue
		}
		if _, err := wr.Write(data); err != nil {
			continue
		}
		total += int64(len(data))
	}
}

func (s *Server) streamWorkspaceArchive(w http.ResponseWriter, r *http.Request, userID, agentID, label string, items []archiveEntry) {
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", attachmentDisposition(label+".zip"))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	zw := zip.NewWriter(w)
	defer zw.Close()
	var total int64
	for _, item := range items {
		zipName := item.zipPath
		if zipName == "" {
			zipName = path.Base(item.name)
		}
		rc, err := s.openWorkspace(r, userID, agentID, item.name)
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(rc, fileCap+1))
		rc.Close()
		if err != nil || int64(len(data)) > fileCap {
			continue
		}
		if total+int64(len(data)) > archiveCap {
			break
		}
		wr, err := zw.Create(zipName)
		if err != nil {
			continue
		}
		if _, err := wr.Write(data); err != nil {
			continue
		}
		total += int64(len(data))
	}
}

func (s *Server) streamBlob(w http.ResponseWriter, name, sum string) {
	blob, ok := s.blobPath(sum)
	if !ok {
		writeText(w, http.StatusNotFound, "Not found\n")
		return
	}
	f, err := os.Open(blob)
	if err != nil {
		writeText(w, http.StatusNotFound, "Not found\n")
		return
	}
	defer f.Close()
	s.streamOut(w, name, f)
}

// streamOut copies a file to the response without buffering the whole body.
func (s *Server) streamOut(w http.ResponseWriter, name string, r io.Reader) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", attachmentDisposition(name))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, io.LimitReader(r, fileCap+1))
}

var errReplace = errors.New("replacing")

// openWorkspace returns a guest file. A paused machine is woken with the
// same helper a chat reply uses. strict stays false, so a failed wake
// keeps the paused notice instead of the routine failure.
func (s *Server) openWorkspace(r *http.Request, userID, agentID, name string) (io.ReadCloser, error) {
	if s.replacing(r.Context(), userID, agentID) {
		return nil, errReplace
	}
	if !safeGuestPath(name) {
		return nil, host.ErrGuest
	}
	vm, err := s.store.LiveVM(r.Context(), userID, agentID)
	if err != nil {
		return nil, err
	}
	var h host.AgentHost
	if vm.HostKind != "" {
		h, _, _ = s.hostConfigFor(vm.HostKind)
	} else {
		h, _, _ = s.hostConfigForAgentID(r.Context(), userID, agentID)
	}
	if h == nil {
		return nil, host.ErrGuest
	}
	endpoint, token, err := s.store.VMCredentials(r.Context(), userID, agentID)
	if err != nil {
		return nil, err
	}
	facts, werr := s.wakeForWork(r.Context(), h, userID, agentID, vm, endpoint, token, vm.State, false)
	if werr != nil {
		return nil, werr
	}
	if facts.State != "" {
		vm.State = facts.State
	}
	if facts.Endpoint != "" {
		endpoint = facts.Endpoint
	}
	if facts.WasPaused {
		if facts.State != "running" {
			return nil, errors.New("not running")
		}
		s.fireAfterRun(r.Context(), userID, agentID)
		endpoint, token, err = s.store.VMCredentials(r.Context(), userID, agentID)
		if err != nil {
			return nil, err
		}
	}
	if vm.State != "running" && vm.State != "paused" {
		return nil, errors.New("not running")
	}
	if endpoint == "" || token == "" {
		return nil, host.ErrGuest
	}
	return h.ReadWorkspace(r.Context(), endpoint, token, name)
}

func (s *Server) workspacePaused(r *http.Request, userID, agentID string) bool {
	vm, err := s.store.LiveVM(r.Context(), userID, agentID)
	return err == nil && vm.State == "paused"
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	p := page{User: user, HasUser: true, CSRF: from(r).CSRF}
	s.attachSearchLight(r, &p)
	s.render(w, http.StatusOK, "searchResults", p)
}

func cleanUploadName(name string) (string, bool) {
	name = strings.TrimSpace(name)
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
		return "", false
	}
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, name)
	if name == "" {
		return "", false
	}
	if len(name) > 180 {
		name = name[:180]
	}
	return name, true
}

func (s *Server) lockNames(agentID string) func() {
	s.fileMu.Lock()
	if s.nameLock == nil {
		s.nameLock = map[string]*sync.Mutex{}
	}
	mu := s.nameLock[agentID]
	if mu == nil {
		mu = &sync.Mutex{}
		s.nameLock[agentID] = mu
	}
	s.fileMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

func nextUploadName(taken map[string]struct{}, name string) (string, bool) {
	if _, ok := taken[name]; !ok {
		return name, true
	}
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for n := 2; n < 10000; n++ {
		cand := base + " (" + strconv.Itoa(n) + ")" + ext
		if _, ok := taken[cand]; !ok {
			return cand, true
		}
	}
	return "", false
}

func pathLine(agentName, fileName string) string {
	return agentName + " got the file at workspace/uploads/" + fileName + ", named in your message."
}

func stoppedCopy(got, total int64) string {
	return "Stopped at " + formatMB(got) + " of " + formatMB(total) + " MB: the connection dropped. Nothing was saved."
}

func formatMB(n int64) string {
	if n < 0 {
		n = 0
	}
	return strconv.FormatFloat(float64(n)/(1024*1024), 'f', 1, 64)
}

func validSHA(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
		default:
			return false
		}
	}
	return true
}

func mimeByName(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".txt", ".md", ".csv", ".log":
		return "text/plain"
	case ".json":
		return "application/json"
	case ".html", ".htm":
		return "text/html"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".pdf":
		return "application/pdf"
	default:
		return "application/octet-stream"
	}
}

func previewKind(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".txt", ".md", ".csv", ".log", ".json", ".html", ".htm", ".xml", ".yaml", ".yml", ".css", ".js", ".go", ".py", ".toml":
		return true
	default:
		return false
	}
}

func safeGuestPath(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, `\`) || strings.ContainsRune(name, 0) {
		return false
	}
	low := strings.ToLower(name)
	if strings.Contains(low, "%2f") || strings.Contains(low, "%5c") || strings.Contains(low, "%00") || strings.Contains(low, "%2e%2e") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}
