package web

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/memorytool"
	"github.com/scott/castbot/internal/run"
	"github.com/scott/castbot/internal/store"
)

const (
	maxMemoryNoteBytes    = 256 << 10
	maxMemoryTarReadBytes = 16 << 20
)

type memoryPanel struct {
	View            string
	NotesHref       string
	SearchHref      string
	SharedHref      string
	Paused          bool
	NoMachine       bool
	NoteLead        string
	NoteRest        string
	LoadError       string
	Notice          string
	Error           string
	Files           []memoryFileItem
	RuntimeFiles    []memoryFileItem
	CanDeleteFiles  bool
	Editor          *memoryEditorView
	Query           string
	Hits            []memoryHitView
	KnowledgeQuery  string
	Knowledge       []knowledgeItemView
	KnowledgeEditor *knowledgeEditorView
	KnowledgeCount  int
}

type memoryFileItem struct {
	Name     string
	Size     string
	EditHref string
	Selected bool
}

type memoryEditorView struct {
	Path      string
	Body      string
	IsNew     bool
	CancelURL string
}

type memoryHitView struct {
	ThreadTitle string
	ThreadKind  string
	Author      string
	Snippet     string
	When        string
	Href        string
}

type knowledgeItemView struct {
	ID       string
	Slug     string
	Title    string
	Tags     string
	Author   string
	Updated  string
	Preview  string
	CanEdit  bool
	EditHref string
	Selected bool
	Revision int
}

type knowledgeEditorView struct {
	ID        string
	Slug      string
	Title     string
	Tags      string
	Body      string
	IsNew     bool
	CancelURL string
}

func safeMemoryNotePath(raw string) (string, bool) {
	raw = strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	raw = strings.TrimPrefix(raw, "memory/")
	raw = strings.TrimPrefix(raw, "/")
	if raw == "" || len(raw) > 180 || strings.ContainsRune(raw, 0) {
		return "", false
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") {
			return "", false
		}
	}
	clean := path.Clean(raw)
	if clean == "" || clean == "." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", false
	}
	if isInternalMemoryFile(clean) {
		return "", false
	}
	return clean, true
}

func isInternalMemoryFile(rel string) bool {
	low := strings.ToLower(strings.TrimPrefix(path.Clean(rel), "/"))
	if low == "memory.db" || strings.HasPrefix(low, "memory.db-") {
		return true
	}
	if low == "context" || strings.HasPrefix(low, "context/") {
		return true
	}
	return false
}

func (s *Server) fillMemory(r *http.Request, user store.User, agent store.Agent, p *page) {
	ctx := r.Context()
	view := r.URL.Query().Get("view")
	if view != "search" && view != "shared" {
		view = "notes"
	}
	base := "/agents/" + url.PathEscape(agent.ID) + "?panel=memory"
	mp := memoryPanel{
		View:       view,
		NotesHref:  base + "&view=notes",
		SearchHref: base + "&view=search",
		SharedHref: base + "&view=shared",
		Notice:     memoryNoticeCopy(r.URL.Query().Get("mnotice")),
		Error:      memoryErrorCopy(r.URL.Query().Get("merr")),
	}
	if notes, err := s.store.ListWorkspaceKnowledge(ctx, user.ID); err == nil {
		mp.KnowledgeCount = len(notes)
	}

	switch view {
	case "notes":
		s.fillMemoryNotes(ctx, r, user, agent, base, &mp)
	case "search":
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		mp.Query = q
		if q != "" {
			hits, err := s.store.SearchAgentMessages(ctx, user.ID, agent.ID, q, 25)
			if err != nil {
				mp.LoadError = "Could not search messages right now."
			} else {
				for _, h := range hits {
					author := agent.Name
					if h.AuthorKind == "user" {
						author = "You"
					}
					title := strings.TrimSpace(h.ThreadTitle)
					if title == "" {
						title = memoryThreadKindLabel(h.ThreadKind)
					}
					href := "/agents/" + url.PathEscape(agent.ID)
					if h.ThreadID != "" {
						href += "?thread=" + url.QueryEscape(h.ThreadID)
					}
					mp.Hits = append(mp.Hits, memoryHitView{
						ThreadTitle: title,
						ThreadKind:  memoryThreadKindLabel(h.ThreadKind),
						Author:      author,
						Snippet:     strings.TrimSpace(h.Snippet),
						When:        shortWhen(h.CreatedAt),
						Href:        href,
					})
				}
			}
		}
	case "shared":
		kq := strings.TrimSpace(r.URL.Query().Get("kq"))
		mp.KnowledgeQuery = kq
		var notes []store.WorkspaceKnowledge
		var snippets map[string]string
		if kq != "" {
			hits, err := s.store.SearchWorkspaceKnowledge(ctx, user.ID, kq, 30)
			if err != nil {
				mp.LoadError = "Could not search workspace knowledge."
			} else {
				snippets = map[string]string{}
				for _, h := range hits {
					notes = append(notes, h.Note)
					snippets[h.Note.ID] = strings.TrimSpace(h.Snippet)
				}
			}
		} else {
			list, err := s.store.ListWorkspaceKnowledge(ctx, user.ID)
			if err != nil {
				mp.LoadError = "Could not load workspace knowledge."
			} else {
				notes = list
			}
		}
		editID := strings.TrimSpace(r.URL.Query().Get("kedit"))
		for _, n := range notes {
			preview := ""
			if snippets != nil && snippets[n.ID] != "" {
				preview = snippets[n.ID]
			} else {
				preview = clipRunes(strings.TrimSpace(strings.ReplaceAll(n.BodyMD, "\n", " ")), 140)
			}
			canEdit := user.Role == "owner" || n.UserID == user.ID
			mp.Knowledge = append(mp.Knowledge, knowledgeItemView{
				ID:       n.ID,
				Slug:     n.Slug,
				Title:    n.Title,
				Tags:     n.Tags,
				Author:   n.AuthorName,
				Updated:  shortWhen(n.UpdatedAt),
				Preview:  preview,
				CanEdit:  canEdit,
				EditHref: base + "&view=shared&kedit=" + url.QueryEscape(n.ID),
				Selected: editID == n.ID,
				Revision: n.Revision,
			})
		}
		if r.URL.Query().Get("knew") == "1" {
			mp.KnowledgeEditor = &knowledgeEditorView{
				IsNew:     true,
				CancelURL: mp.SharedHref,
			}
		} else if editID != "" {
			if note, err := s.store.GetWorkspaceKnowledge(ctx, user.ID, editID); err == nil {
				mp.KnowledgeEditor = &knowledgeEditorView{
					ID:        note.ID,
					Slug:      note.Slug,
					Title:     note.Title,
					Tags:      note.Tags,
					Body:      note.BodyMD,
					IsNew:     false,
					CancelURL: mp.SharedHref,
				}
			}
		}
	}
	p.Memory = mp
}

func (s *Server) fillMemoryNotes(ctx context.Context, r *http.Request, user store.User, agent store.Agent, base string, mp *memoryPanel) {
	vm, err := s.store.LiveVM(ctx, user.ID, agent.ID)
	if err != nil {
		mp.NoMachine = true
		return
	}
	if vm.State != "running" {
		mp.Paused = true
		mp.NoteLead = agent.Name + " is " + vm.State + "."
		mp.NoteRest = " Wake the machine to inspect or edit memory/ notes. Cross-thread search and shared workspace knowledge remain available while paused."
		return
	}
	h, _, _ := s.hostConfigForVM(agent, vm)
	if h == nil {
		mp.LoadError = "Machine connection is unavailable."
		return
	}
	endpoint, token, err := s.store.VMCredentials(ctx, user.ID, agent.ID)
	if err != nil || endpoint == "" || token == "" {
		mp.LoadError = "Could not load machine credentials."
		return
	}
	listed, usedPerFile, err := s.listGuestMemoryFiles(ctx, h, endpoint, token)
	if err != nil {
		mp.LoadError = "Could not read memory/ from the machine right now."
		return
	}
	mp.CanDeleteFiles = usedPerFile
	sort.Slice(listed, func(i, j int) bool {
		if listed[i].Name == "notes.md" && listed[j].Name != "notes.md" {
			return true
		}
		if listed[j].Name == "notes.md" && listed[i].Name != "notes.md" {
			return false
		}
		return listed[i].Name < listed[j].Name
	})

	editRel := strings.TrimSpace(r.URL.Query().Get("edit"))
	hasNotesMD := false
	for _, f := range listed {
		if isInternalMemoryFile(f.Name) {
			mp.RuntimeFiles = append(mp.RuntimeFiles, memoryFileItem{
				Name: f.Name,
				Size: humanBytes(f.Size),
			})
			continue
		}
		if f.Name == "notes.md" {
			hasNotesMD = true
		}
		mp.Files = append(mp.Files, memoryFileItem{
			Name:     f.Name,
			Size:     humanBytes(f.Size),
			EditHref: base + "&view=notes&edit=" + url.QueryEscape(f.Name),
			Selected: editRel == f.Name,
		})
	}
	if r.URL.Query().Get("new") == "1" {
		defaultPath := "notes.md"
		if hasNotesMD {
			defaultPath = ""
		}
		mp.Editor = &memoryEditorView{
			Path:      defaultPath,
			IsNew:     true,
			CancelURL: mp.NotesHref,
		}
	} else if editRel != "" {
		if clean, ok := safeMemoryNotePath(editRel); ok {
			body, err := s.readGuestMemoryFile(ctx, h, endpoint, token, clean)
			if err != nil {
				mp.Error = "Could not open " + clean + "."
			} else {
				mp.Editor = &memoryEditorView{
					Path:      clean,
					Body:      body,
					IsNew:     false,
					CancelURL: mp.NotesHref,
				}
			}
		}
	}
}

func (s *Server) listGuestMemoryFiles(ctx context.Context, h host.AgentHost, endpoint, token string) ([]host.WorkspaceFile, bool, error) {
	if mh, ok := h.(host.MemoryFileHost); ok {
		files, err := mh.ListMemoryFiles(ctx, endpoint, token)
		if err == nil {
			return files, true, nil
		}
		if !errors.Is(err, host.ErrNoMemoryFiles) {
			return nil, false, err
		}
	}
	rc, err := h.ExportMemory(ctx, endpoint, token)
	if err != nil {
		return nil, false, err
	}
	defer rc.Close()
	tr := tar.NewReader(io.LimitReader(rc, maxMemoryTarReadBytes))
	var out []host.WorkspaceFile
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false, err
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != '\x00' {
			continue
		}
		name := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(hdr.Name, "\\", "/")), "/")
		if name == "" || name == "." || strings.HasPrefix(name, "../") {
			continue
		}
		out = append(out, host.WorkspaceFile{Name: name, Size: hdr.Size})
	}
	return out, false, nil
}

func (s *Server) readGuestMemoryFile(ctx context.Context, h host.AgentHost, endpoint, token, rel string) (string, error) {
	if mh, ok := h.(host.MemoryFileHost); ok {
		rc, err := mh.ReadMemoryFile(ctx, endpoint, token, rel)
		if err == nil {
			defer rc.Close()
			raw, err := io.ReadAll(io.LimitReader(rc, maxMemoryNoteBytes+1))
			if err != nil {
				return "", err
			}
			if len(raw) > maxMemoryNoteBytes {
				return "", errors.New("file too large to edit in panel")
			}
			return string(raw), nil
		}
		if !errors.Is(err, host.ErrNoMemoryFiles) && !errors.Is(err, host.ErrNotFound) {
			return "", err
		}
	}
	rc, err := h.ExportMemory(ctx, endpoint, token)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	tr := tar.NewReader(io.LimitReader(rc, maxMemoryTarReadBytes))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != '\x00' {
			continue
		}
		name := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(hdr.Name, "\\", "/")), "/")
		if name != rel {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(tr, maxMemoryNoteBytes+1))
		if err != nil {
			return "", err
		}
		if len(raw) > maxMemoryNoteBytes {
			return "", errors.New("file too large to edit in panel")
		}
		return string(raw), nil
	}
	return "", host.ErrNotFound
}

func (s *Server) writeGuestMemoryFile(ctx context.Context, h host.AgentHost, endpoint, token, rel string, data []byte) error {
	if mh, ok := h.(host.MemoryFileHost); ok {
		err := mh.WriteMemoryFile(ctx, endpoint, token, rel, bytes.NewReader(data))
		if err == nil {
			return nil
		}
		if !errors.Is(err, host.ErrNoMemoryFiles) {
			return err
		}
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	hdr := &tar.Header{
		Name:     rel,
		Mode:     0o644,
		Size:     int64(len(data)),
		ModTime:  time.Unix(0, 0).UTC(),
		Typeflag: tar.TypeReg,
		Format:   tar.FormatUSTAR,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	if _, err := tw.Write(data); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return h.ImportMemory(ctx, endpoint, token, bytes.NewReader(buf.Bytes()))
}

func (s *Server) saveMemoryFile(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	if s.refuseReplacing(w, r, user.ID, agent.ID) {
		return
	}
	rel, ok := safeMemoryNotePath(r.FormValue("path"))
	if !ok {
		s.redirectMemory(w, r, agent.ID, "notes", "", "bad_path")
		return
	}
	body := r.FormValue("body")
	if len(body) > maxMemoryNoteBytes {
		s.redirectMemory(w, r, agent.ID, "notes", "", "too_large")
		return
	}
	vm, err := s.store.LiveVM(r.Context(), user.ID, agent.ID)
	h, _, _ := s.hostConfigForVM(agent, vm)
	if err != nil || vm.State != "running" || h == nil {
		s.redirectMemory(w, r, agent.ID, "notes", "", "not_running")
		return
	}
	endpoint, token, err := s.store.VMCredentials(r.Context(), user.ID, agent.ID)
	if err != nil || endpoint == "" || token == "" {
		s.redirectMemory(w, r, agent.ID, "notes", "", "save_failed")
		return
	}
	if err := s.writeGuestMemoryFile(r.Context(), h, endpoint, token, rel, []byte(body)); err != nil {
		s.redirectMemory(w, r, agent.ID, "notes", "", "save_failed")
		return
	}
	s.redirectMemory(w, r, agent.ID, "notes", "saved", "")
}

func (s *Server) deleteMemoryFile(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	if s.refuseReplacing(w, r, user.ID, agent.ID) {
		return
	}
	rel, ok := safeMemoryNotePath(r.FormValue("path"))
	if !ok {
		s.redirectMemory(w, r, agent.ID, "notes", "", "bad_path")
		return
	}
	vm, err := s.store.LiveVM(r.Context(), user.ID, agent.ID)
	h, _, _ := s.hostConfigForVM(agent, vm)
	if err != nil || vm.State != "running" || h == nil {
		s.redirectMemory(w, r, agent.ID, "notes", "", "not_running")
		return
	}
	endpoint, token, err := s.store.VMCredentials(r.Context(), user.ID, agent.ID)
	if err != nil || endpoint == "" || token == "" {
		s.redirectMemory(w, r, agent.ID, "notes", "", "delete_failed")
		return
	}
	mh, ok := h.(host.MemoryFileHost)
	if !ok {
		s.redirectMemory(w, r, agent.ID, "notes", "", "delete_replace")
		return
	}
	if err := mh.DeleteMemoryFile(r.Context(), endpoint, token, rel); err != nil {
		if errors.Is(err, host.ErrNoMemoryFiles) {
			s.redirectMemory(w, r, agent.ID, "notes", "", "delete_replace")
			return
		}
		s.redirectMemory(w, r, agent.ID, "notes", "", "delete_failed")
		return
	}
	s.redirectMemory(w, r, agent.ID, "notes", "deleted", "")
}

func (s *Server) saveWorkspaceKnowledge(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	_, err = s.store.SaveWorkspaceKnowledge(
		r.Context(),
		user.ID,
		r.FormValue("note_id"),
		r.FormValue("slug"),
		r.FormValue("title"),
		r.FormValue("body"),
		r.FormValue("tags"),
	)
	if err != nil {
		code := "ksave_failed"
		switch {
		case errors.Is(err, store.ErrKnowledgeForbidden):
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		case errors.Is(err, store.ErrNotFound):
			http.Error(w, "Not found", http.StatusNotFound)
			return
		case errors.Is(err, store.ErrConflict):
			code = "kslug_taken"
		case errors.Is(err, store.ErrInvalid):
			code = "kinvalid"
		case errors.Is(err, store.ErrKnowledgeLimit):
			code = "klimit"
		}
		s.redirectMemory(w, r, agent.ID, "shared", "", code)
		return
	}
	s.redirectMemory(w, r, agent.ID, "shared", "ksaved", "")
}

func (s *Server) deleteWorkspaceKnowledge(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	if err := s.store.DeleteWorkspaceKnowledge(r.Context(), user.ID, r.FormValue("note_id")); err != nil {
		switch {
		case errors.Is(err, store.ErrKnowledgeForbidden):
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		case errors.Is(err, store.ErrNotFound):
			http.Error(w, "Not found", http.StatusNotFound)
			return
		}
		s.redirectMemory(w, r, agent.ID, "shared", "", "kdelete_failed")
		return
	}
	s.redirectMemory(w, r, agent.ID, "shared", "kdeleted", "")
}

func (s *Server) redirectMemory(w http.ResponseWriter, r *http.Request, agentID, view, notice, errCode string) {
	q := url.Values{}
	q.Set("panel", "memory")
	q.Set("view", view)
	if notice != "" {
		q.Set("mnotice", notice)
	}
	if errCode != "" {
		q.Set("merr", errCode)
	}
	target := "/agents/" + url.PathEscape(agentID) + "?" + q.Encode()
	http.Redirect(w, r, target, http.StatusSeeOther)
}

type memoryToolArgs struct {
	Query string `json:"query"`
	Slug  string `json:"slug"`
	Limit int    `json:"limit"`
}

func (s *Server) machineMemory(w http.ResponseWriter, r *http.Request, userID, name string, raw json.RawMessage) {
	agentID := r.PathValue("id")
	if name == memorytool.ToolSearchMemory {
		if !s.agentAllowsOwnerTools(r.Context(), userID, agentID) {
			writeAgentResult(w, "That request was rejected.", true)
			return
		}
	} else {
		if !s.agentAllowsWorkspaceRead(r.Context(), userID, agentID) {
			writeAgentResult(w, "That request was rejected.", true)
			return
		}
	}
	var args memoryToolArgs
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &args); err != nil {
			writeAgentResult(w, "That request was rejected.", true)
			return
		}
	}
	text, failed := s.runMemoryTool(r.Context(), userID, agentID, name, args)
	writeAgentResult(w, text, failed)
}

func (s *Server) maybeMemory(job run.Job) {
	ctx := context.Background()
	if job.UserID == "" || job.RunID == "" || job.AgentID == "" {
		return
	}
	unlock := s.lockCreate(job.RunID)
	defer unlock()
	reply, err := s.store.LatestAgentReply(ctx, job.UserID, job.RunID)
	if err != nil {
		return
	}
	visible, req, ok := memorytool.Parse(reply.Body)
	if !ok {
		return
	}
	if req.Tool == memorytool.ToolSearchMemory {
		if !s.runAllowsOwnerTools(ctx, job.UserID, job.RunID, job.MessageID) {
			return
		}
	} else {
		if !s.runAllowsWorkspaceRead(ctx, job.UserID, job.RunID, job.MessageID) {
			return
		}
	}
	text, failed := s.runMemoryTool(ctx, job.UserID, job.AgentID, req.Tool, memoryToolArgs{
		Query: req.Query,
		Slug:  req.Slug,
		Limit: req.Limit,
	})
	body := strings.TrimSpace(visible)
	report := strings.TrimSpace(text)
	switch {
	case body == "":
		body = clipBytes(report, 8000)
	case failed || !reportSeen(body, report):
		body = joinLimit(body, report, 8000)
	}
	body, _ = redactSecrets(body)
	s.replaceReply(ctx, job.UserID, reply.ID, body)
}

func (s *Server) runMemoryTool(ctx context.Context, userID, agentID, name string, args memoryToolArgs) (string, bool) {
	limit := args.Limit
	if limit <= 0 {
		limit = 10
	}
	if limit > 25 {
		limit = 25
	}
	switch name {
	case memorytool.ToolSearchMemory:
		q := strings.TrimSpace(args.Query)
		if q == "" {
			return "Pass a non-empty query to search_memory.", true
		}
		hits, err := s.store.SearchAgentMessages(ctx, userID, agentID, q, limit)
		if err != nil {
			return "Could not search memory right now.", true
		}
		if len(hits) == 0 {
			return fmt.Sprintf("No earlier messages matched %q.", q), false
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Found %d matching messages across past threads:\n", len(hits))
		for _, h := range hits {
			who := "agent"
			if h.AuthorKind == "user" {
				who = "user"
			}
			title := strings.TrimSpace(h.ThreadTitle)
			if title == "" {
				title = h.ThreadKind
			}
			fmt.Fprintf(&b, "- [%s | %s | %s] %s\n", title, who, h.CreatedAt, strings.TrimSpace(h.Snippet))
		}
		return clipBytes(strings.TrimSpace(b.String()), 7900), false
	case memorytool.ToolListKnowledge:
		notes, err := s.store.ListWorkspaceKnowledge(ctx, userID)
		if err != nil {
			return "Could not read workspace knowledge right now.", true
		}
		return clipBytes(store.FormatKnowledgeList(notes), 7900), false
	case memorytool.ToolSearchKnowledge:
		q := strings.TrimSpace(args.Query)
		if q == "" {
			return "Pass a non-empty query to search_knowledge.", true
		}
		hits, err := s.store.SearchWorkspaceKnowledge(ctx, userID, q, limit)
		if err != nil {
			return "Could not search workspace knowledge right now.", true
		}
		if len(hits) == 0 {
			return fmt.Sprintf("No shared workspace knowledge notes matched %q.", q), false
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Matching shared workspace knowledge (%d):\n", len(hits))
		for _, h := range hits {
			fmt.Fprintf(&b, "- %s (slug: %s): %s\n", h.Note.Title, h.Note.Slug, strings.TrimSpace(h.Snippet))
		}
		return clipBytes(strings.TrimSpace(b.String()), 7900), false
	case memorytool.ToolReadKnowledge:
		slug := strings.TrimSpace(args.Slug)
		if slug == "" {
			return "Pass a note slug to read_knowledge. Call list_knowledge to see available notes.", true
		}
		note, err := s.store.GetWorkspaceKnowledge(ctx, userID, slug)
		if err != nil {
			return fmt.Sprintf("Shared workspace knowledge note %q was not found.", slug), true
		}
		var b strings.Builder
		fmt.Fprintf(&b, "# %s (slug: %s)\n", note.Title, note.Slug)
		if note.Tags != "" {
			fmt.Fprintf(&b, "Tags: %s\n", note.Tags)
		}
		fmt.Fprintf(&b, "Updated: %s\n\n%s", note.UpdatedAt, note.BodyMD)
		return clipBytes(b.String(), memorytool.ReadCap-128), false
	default:
		return "That request was rejected.", true
	}
}

func memoryThreadKindLabel(kind string) string {
	switch kind {
	case "dm":
		return "Direct chat"
	case "routine":
		return "Routine"
	case "cli":
		return "Cast CLI"
	case "external":
		return "Inbound chat"
	case "group":
		return "Group"
	default:
		return "Thread"
	}
}

func shortWhen(ts string) string {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return ts
	}
	return t.UTC().Format("Jan 2 15:04 UTC")
}

func humanBytes(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
}

func memoryNoticeCopy(code string) string {
	switch code {
	case "saved":
		return "Memory note saved."
	case "deleted":
		return "Memory note deleted."
	case "ksaved":
		return "Shared workspace knowledge saved."
	case "kdeleted":
		return "Shared workspace knowledge deleted."
	default:
		return ""
	}
}

func memoryErrorCopy(code string) string {
	switch code {
	case "bad_path":
		return "Enter a valid relative note path under memory/ (for example notes.md or topics/deploy.md)."
	case "too_large":
		return "Memory notes edited here are limited to 256 KB."
	case "not_running":
		return "Wake the machine before saving or deleting memory/ files."
	case "delete_replace":
		return "Replace this machine to enable deleting memory files, or clear the note text."
	case "save_failed":
		return "Could not save that memory note to the machine."
	case "delete_failed":
		return "Could not delete that memory note."
	case "kslug_taken":
		return "Another workspace knowledge note already uses that slug."
	case "kinvalid":
		return "Title is required and body must be under 64 KB."
	case "klimit":
		return "This workspace reached its limit of 200 shared knowledge notes."
	case "ksave_failed":
		return "Could not save workspace knowledge note."
	case "kdelete_failed":
		return "Could not delete workspace knowledge note."
	default:
		return ""
	}
}
