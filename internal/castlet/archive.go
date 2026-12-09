package castlet

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/scott/castbot/internal/tooliso"
)

// archiveCap is the small machine disk. A larger header is cut down to this.
const archiveCap = 50 << 30

const archiveLimitHeader = "X-Castbot-Archive-Limit"

// archivePartialHeader tells the control plane this guest can take the
// archive in more than one request. archiveFinalHeader is "0" on every
// request except the last. The last request applies directory modes.
const archivePartialHeader = "X-Castbot-Archive-Partial"
const archiveFinalHeader = "X-Castbot-Archive-Final"

// archiveModesFile stores directory modes until the last piece.
// It sits in castlet state, outside the copied trees.
const archiveModesFile = "archive-modes.json"

// dirModeCap is the largest modes file. A bigger file is refused.
const dirModeCap = 8 << 20

// localRoot is /app/.local when the agent dir is /app/agent.
// A test agent dir that is not named agent keeps .local inside that dir.
func (s *Supervisor) localRoot() string {
	if s.cfg.LocalDir != "" {
		return s.cfg.LocalDir
	}
	if filepath.Base(s.cfg.AgentDir) == "agent" {
		return filepath.Join(filepath.Dir(s.cfg.AgentDir), ".local")
	}
	return filepath.Join(s.cfg.AgentDir, ".local")
}

func (s *Supervisor) archiveDirs() []archiveDir {
	return []archiveDir{
		{key: "memory", dir: filepath.Join(s.cfg.AgentDir, "memory")},
		{key: "workspace", dir: filepath.Join(s.cfg.AgentDir, "workspace")},
		{key: "local", dir: s.localRoot()},
	}
}

type archiveDir struct {
	key string
	dir string
}

// archiveMiss is one archive path the guest could not read.
// The text is the HTTP body. It has no file contents.
type archiveMiss struct{ path string }

func (e *archiveMiss) Error() string {
	if e == nil || e.path == "" {
		return "unreadable"
	}
	return "unreadable " + e.path
}

func (s *Supervisor) exportArchive(w http.ResponseWriter, r *http.Request) {
	if miss := s.unreadableArchive(); miss != nil {
		http.Error(w, miss.Error(), http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set(archivePartialHeader, "1")
	tw := tar.NewWriter(w)
	for _, root := range s.archiveDirs() {
		if _, err := os.Lstat(root.dir); err != nil {
			continue
		}
		err := filepath.WalkDir(root.dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d == nil || p == root.dir {
				return err
			}
			rel, err := filepath.Rel(root.dir, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if !plainRel(rel) {
				return errOutside
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			hdr, err := archiveHeader(root.key+"/"+rel, info, p)
			if err != nil {
				return err
			}
			if hdr == nil {
				return nil
			}
			var body io.ReadCloser
			if hdr.Typeflag == tar.TypeReg || hdr.Typeflag == tar.TypeRegA {
				body, err = tooliso.OpenUnder(root.dir, rel)
				if err != nil {
					return err
				}
				defer body.Close()
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			if body == nil {
				return nil
			}
			n, err := io.Copy(tw, io.LimitReader(body, hdr.Size))
			if err != nil {
				return err
			}
			if n != hdr.Size {
				return io.ErrUnexpectedEOF
			}
			return nil
		})
		if err != nil {
			_ = tw.Close()
			return
		}
	}
	_ = tw.Close()
}

// unreadableArchive opens every regular file before the tar starts.
// A failure names that path and does not copy its bytes.
func (s *Supervisor) unreadableArchive() *archiveMiss {
	for _, root := range s.archiveDirs() {
		if _, err := os.Lstat(root.dir); err != nil {
			continue
		}
		var miss *archiveMiss
		err := filepath.WalkDir(root.dir, func(p string, d fs.DirEntry, err error) error {
			name := root.key
			if p != root.dir {
				if rel, relErr := filepath.Rel(root.dir, p); relErr == nil {
					rel = filepath.ToSlash(rel)
					if plainRel(rel) {
						name = root.key + "/" + rel
					}
				}
			}
			if err != nil || d == nil {
				miss = &archiveMiss{path: name}
				return errWalkStop
			}
			if p == root.dir {
				return nil
			}
			rel, relErr := filepath.Rel(root.dir, p)
			if relErr != nil {
				miss = &archiveMiss{path: root.key}
				return errWalkStop
			}
			rel = filepath.ToSlash(rel)
			if !plainRel(rel) {
				miss = &archiveMiss{path: root.key}
				return errWalkStop
			}
			info, err := d.Info()
			if err != nil {
				miss = &archiveMiss{path: root.key + "/" + rel}
				return errWalkStop
			}
			if !info.Mode().IsRegular() {
				return nil
			}
			f, err := tooliso.OpenUnder(root.dir, rel)
			if err != nil {
				miss = &archiveMiss{path: root.key + "/" + rel}
				return errWalkStop
			}
			// One byte confirms the open. An empty file returns EOF.
			// The byte is discarded and is not written to the response.
			var probe [1]byte
			_, readErr := f.Read(probe[:])
			f.Close()
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				miss = &archiveMiss{path: root.key + "/" + rel}
				return errWalkStop
			}
			return nil
		})
		if miss != nil {
			return miss
		}
		if err != nil {
			return &archiveMiss{path: root.key}
		}
	}
	return nil
}

func archiveHeader(name string, info os.FileInfo, path string) (*tar.Header, error) {
	mode := info.Mode()
	hdr := &tar.Header{
		Name:    name,
		Mode:    int64(mode.Perm()),
		ModTime: info.ModTime().UTC(),
		Format:  tar.FormatPAX,
	}
	switch {
	case mode&os.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			return nil, err
		}
		if strings.ContainsRune(target, 0) {
			return nil, errOutside
		}
		hdr.Typeflag = tar.TypeSymlink
		hdr.Linkname = target
		if hdr.Mode == 0 {
			hdr.Mode = 0o777
		}
		return hdr, nil
	case mode.IsDir():
		hdr.Typeflag = tar.TypeDir
		hdr.Name = strings.TrimRight(name, "/") + "/"
		if hdr.Mode == 0 {
			hdr.Mode = 0o755
		}
		return hdr, nil
	case mode.IsRegular():
		hdr.Typeflag = tar.TypeReg
		hdr.Size = info.Size()
		if hdr.Mode == 0 {
			hdr.Mode = 0o644
		}
		return hdr, nil
	default:
		return nil, nil
	}
}

func (s *Supervisor) importArchive(w http.ResponseWriter, r *http.Request) {
	limit := archiveLimit(r)
	if limit < 0 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	// One replace sends pieces in order. The lock keeps the modes file
	// aligned with the tree those pieces create.
	s.archiveMu.Lock()
	defer s.archiveMu.Unlock()
	for _, root := range s.archiveDirs() {
		if root.key == "local" {
			continue
		}
		if info, err := os.Lstat(root.dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if err := os.MkdirAll(root.dir, 0o755); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
	}
	h := sha256.New()
	body := &capRead{r: r.Body, limit: limit}
	tr := tar.NewReader(io.TeeReader(body, h))
	var files int
	var memory int64
	var dirs []archivedDir
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if errors.Is(err, errTooBig) || body.tooBig {
			http.Error(w, "too big", http.StatusRequestEntityTooLarge)
			return
		}
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		n, mem, err := s.extractEntry(tr, hdr, limit, &dirs)
		if errors.Is(err, errTooBig) {
			http.Error(w, "too big", http.StatusRequestEntityTooLarge)
			return
		}
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		files += n
		memory += mem
	}
	if _, err := io.Copy(h, body); err != nil {
		if errors.Is(err, errTooBig) || body.tooBig {
			http.Error(w, "too big", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if body.tooBig {
		http.Error(w, "too big", http.StatusRequestEntityTooLarge)
		return
	}
	if err := s.finishArchiveModes(archiveFinal(r), dirs); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(archiveResult{
		SHA256: hex.EncodeToString(sum[:]),
		Files:  files,
		Memory: memory,
		Bytes:  body.n,
	})
}

type archiveResult struct {
	SHA256 string `json:"sha256"`
	Files  int    `json:"files"`
	Memory int64  `json:"memory"`
	Bytes  int64  `json:"bytes"`
}

// archivedDir is a directory outside the agent tree whose mode is applied
// after its children exist. A module cache directory is often mode 0550.
type archivedDir struct {
	path string
	mode os.FileMode
}

func restoreDirModes(dirs []archivedDir) error {
	for _, dir := range dirs {
		if err := chmodOpenedDir(dir.path, dir.mode); err != nil {
			return err
		}
	}
	return nil
}

func archiveFinal(r *http.Request) bool {
	return strings.TrimSpace(r.Header.Get(archiveFinalHeader)) != "0"
}

// storedDir is one directory mode waiting for the last archive piece.
type storedDir struct {
	Path string `json:"path"`
	Mode uint32 `json:"mode"`
}

func (s *Supervisor) finishArchiveModes(final bool, dirs []archivedDir) error {
	if !final {
		return s.appendDirModes(dirs)
	}
	return s.finishDirModes(dirs)
}

func (s *Supervisor) appendDirModes(dirs []archivedDir) error {
	have, err := s.readDirModes()
	if err != nil {
		return err
	}
	if len(dirs) == 0 && len(have) == 0 {
		return nil
	}
	return s.writeDirModes(append(have, dirs...))
}

func (s *Supervisor) finishDirModes(dirs []archivedDir) error {
	have, err := s.readDirModes()
	if err != nil {
		return err
	}
	all := append(have, dirs...)
	for i := range all {
		all[i].path = filepath.Clean(all[i].path)
		mode := all[i].mode.Perm()
		if mode == 0 {
			mode = 0o755
		}
		all[i].mode = mode
		if !s.ownLocalDir(all[i].path) {
			return errors.New("dir mode")
		}
	}
	deeperFirst(all)
	if err := restoreDirModes(all); err != nil {
		return err
	}
	err = os.Remove(s.dirModePath())
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// deeperFirst applies a child before its parent. A parent mode without
// owner execute would block the child chmod.
func deeperFirst(dirs []archivedDir) {
	sort.SliceStable(dirs, func(i, j int) bool {
		return strings.Count(dirs[i].path, string(os.PathSeparator)) > strings.Count(dirs[j].path, string(os.PathSeparator))
	})
}

func (s *Supervisor) dirModePath() string {
	return filepath.Join(s.stateDir(), archiveModesFile)
}

func (s *Supervisor) ownLocalDir(path string) bool {
	root := filepath.Clean(s.localRoot())
	path = filepath.Clean(path)
	if root == "" || root == "." || root == string(os.PathSeparator) || path == root {
		return false
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "" || rel == "." {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return false
	}
	return !strings.ContainsRune(rel, 0)
}

func (s *Supervisor) readDirModes() ([]archivedDir, error) {
	f, err := os.OpenFile(s.dirModePath(), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > dirModeCap {
		return nil, errors.New("dir mode")
	}
	var stored []storedDir
	if err := json.NewDecoder(io.LimitReader(f, dirModeCap)).Decode(&stored); err != nil {
		return nil, err
	}
	out := make([]archivedDir, 0, len(stored))
	for _, item := range stored {
		mode := os.FileMode(item.Mode) & os.ModePerm
		if mode == 0 {
			mode = 0o755
		}
		out = append(out, archivedDir{path: filepath.Clean(item.Path), mode: mode})
	}
	return out, nil
}

func (s *Supervisor) writeDirModes(dirs []archivedDir) error {
	stored := make([]storedDir, 0, len(dirs))
	for _, dir := range dirs {
		path := filepath.Clean(dir.path)
		if !s.ownLocalDir(path) {
			return errors.New("dir mode")
		}
		mode := dir.mode.Perm()
		if mode == 0 {
			mode = 0o755
		}
		stored = append(stored, storedDir{Path: path, Mode: uint32(mode)})
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.stateDir(), 0o700); err != nil {
		return err
	}
	tmp := s.dirModePath() + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	_, werr := f.Write(raw)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil || serr != nil || cerr != nil {
		os.Remove(tmp)
		if werr != nil {
			return werr
		}
		if serr != nil {
			return serr
		}
		return cerr
	}
	return os.Rename(tmp, s.dirModePath())
}

func archiveLimit(r *http.Request) int64 {
	v := strings.TrimSpace(r.Header.Get(archiveLimitHeader))
	if v == "" {
		return archiveCap
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return -1
	}
	if n > archiveCap {
		return archiveCap
	}
	return n
}

func (s *Supervisor) extractEntry(tr *tar.Reader, hdr *tar.Header, limit int64, dirs *[]archivedDir) (files int, memory int64, err error) {
	if hdr.Size < 0 || hdr.Size > limit {
		return 0, 0, errTooBig
	}
	key, rel, ok := splitArchive(hdr.Name)
	if !ok {
		return 0, 0, errOutside
	}
	root := s.dirFor(key)
	if rel == "" {
		if hdr.Typeflag == tar.TypeDir {
			return 0, 0, os.MkdirAll(root, 0o755)
		}
		return 0, 0, errOutside
	}
	full := filepath.Join(root, filepath.FromSlash(rel))
	if !under(root, full) {
		return 0, 0, errOutside
	}
	if err := ensureParent(root, full); err != nil {
		return 0, 0, err
	}
	switch hdr.Typeflag {
	case tar.TypeDir:
		if err := existingLink(full); err != nil {
			return 0, 0, err
		}
		if relPath, ok := agentRel(s.cfg.AgentDir, full); ok {
			if err := tooliso.MkdirAllUnder(s.cfg.AgentDir, relPath, uint32(agentDirMode)); err != nil {
				return 0, 0, err
			}
			return 0, 0, nil
		}
		mode := dirMode(hdr.Mode)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return 0, 0, err
		}
		// Keep the directory writable until every child has been created.
		// A later piece of the same replace can add children, so a partial
		// import stores the mode and does not apply it yet.
		if err := os.MkdirAll(full, 0o755); err != nil {
			return 0, 0, err
		}
		if dirs != nil {
			*dirs = append(*dirs, archivedDir{path: full, mode: mode})
		}
		return 0, 0, nil
	case tar.TypeSymlink:
		if strings.ContainsRune(hdr.Linkname, 0) || hdr.Linkname == "" {
			return 0, 0, errOutside
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return 0, 0, err
		}
		if err := ensureParent(root, full); err != nil {
			return 0, 0, err
		}
		_ = os.Remove(full)
		return 0, 0, os.Symlink(hdr.Linkname, full)
	case tar.TypeReg, tar.TypeRegA:
		if err := existingLink(full); err != nil {
			return 0, 0, err
		}
		if relPath, ok := agentRel(s.cfg.AgentDir, full); ok {
			if err := tooliso.MkdirAllUnder(s.cfg.AgentDir, filepath.Dir(relPath), uint32(agentDirMode)); err != nil {
				return 0, 0, err
			}
			mode := uint32(agentSharedMode(fileMode(hdr.Mode)))
			f, err := openShared(s.cfg.AgentDir, relPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
			if err != nil {
				return 0, 0, err
			}
			n, err := io.Copy(f, io.LimitReader(tr, hdr.Size))
			cerr := f.Close()
			if err != nil || cerr != nil || n != hdr.Size {
				if err == nil {
					err = io.ErrUnexpectedEOF
				}
				return 0, 0, err
			}
			if key == "workspace" {
				files = 1
			}
			if key == "memory" {
				memory = n
			}
			return files, memory, nil
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return 0, 0, err
		}
		if err := ensureParent(root, full); err != nil {
			return 0, 0, err
		}
		mode := fileMode(hdr.Mode)
		n, err := writeFreshStream(filepath.Dir(full), filepath.Base(full), tr, mode, hdr.Size)
		if err != nil || n != hdr.Size {
			if err == nil {
				err = io.ErrUnexpectedEOF
			}
			return 0, 0, err
		}
		if key == "workspace" {
			files = 1
		}
		if key == "memory" {
			memory = n
		}
		return files, memory, nil
	default:
		return 0, 0, errOutside
	}
}

func (s *Supervisor) dirFor(key string) string {
	for _, root := range s.archiveDirs() {
		if root.key == key {
			return root.dir
		}
	}
	return ""
}

func splitArchive(name string) (key, rel string, ok bool) {
	name = strings.TrimPrefix(name, "./")
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, `\`) || strings.ContainsRune(name, 0) {
		return "", "", false
	}
	name = strings.TrimSuffix(name, "/")
	parts := strings.Split(name, "/")
	switch parts[0] {
	case "memory", "workspace", "local":
	default:
		return "", "", false
	}
	for _, part := range parts[1:] {
		if part == "" || part == "." || part == ".." {
			return "", "", false
		}
	}
	return parts[0], strings.Join(parts[1:], "/"), true
}

func plainRel(rel string) bool {
	if rel == "" || rel == "." || strings.HasPrefix(rel, "/") || strings.Contains(rel, `\`) || strings.ContainsRune(rel, 0) {
		return false
	}
	for _, part := range strings.Split(rel, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func existingLink(full string) error {
	info, err := os.Lstat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errOutside
	}
	return nil
}

func fileMode(mode int64) os.FileMode {
	m := os.FileMode(mode) & os.ModePerm
	if m == 0 {
		return 0o644
	}
	return m
}

func dirMode(mode int64) os.FileMode {
	m := os.FileMode(mode) & os.ModePerm
	if m == 0 {
		return 0o755
	}
	return m
}

var errTooBig = errors.New("too big")

// errWalkStop ends a preflight walk after the missed path is recorded.
var errWalkStop = errors.New("stop")

type capRead struct {
	r      io.Reader
	limit  int64
	n      int64
	tooBig bool
}

func (c *capRead) Read(p []byte) (int, error) {
	if c.tooBig {
		return 0, errTooBig
	}
	if c.limit >= 0 && c.n >= c.limit && len(p) > 0 {
		var one [1]byte
		n, err := c.r.Read(one[:])
		if n > 0 {
			c.n += int64(n)
			c.tooBig = true
			return 0, errTooBig
		}
		return 0, err
	}
	remain := int64(len(p))
	if c.limit >= 0 && remain > c.limit-c.n+1 {
		remain = c.limit - c.n + 1
	}
	n, err := c.r.Read(p[:remain])
	c.n += int64(n)
	if c.limit >= 0 && c.n > c.limit {
		c.tooBig = true
		return n, errTooBig
	}
	return n, err
}
