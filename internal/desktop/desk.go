package desktop

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

// Icon tiles on the left of the desktop. The browser window opens to their right.
const (
	iconX    int16 = 36
	iconW    int16 = 72
	iconH    int16 = 48
	iconStep int   = 108
	iconY0   int16 = 40
	iconHit  int16 = 96

	filesX int16 = 220
	filesY int16 = 64
	filesW int16 = 560
	filesH int16 = 480
)

type iconSpec struct {
	label string
	tile  [3]uint8
	glyph [3]uint8
}

var deskIcons = []iconSpec{
	{label: "Browser", tile: [3]uint8{61, 126, 166}, glyph: [3]uint8{232, 238, 242}},
	{label: "Terminal", tile: [3]uint8{47, 143, 107}, glyph: [3]uint8{20, 32, 28}},
	{label: "Files", tile: [3]uint8{196, 161, 90}, glyph: [3]uint8{247, 244, 238}},
}

// desk captures the display and injects pointer and keyboard events.
// When no desktop session is running it also draws the launcher. Frames are
// the whole screen, so the owner sees the desktop rather than only the browser.
type desk struct {
	mu         sync.Mutex
	X          *xgb.Conn
	display    string
	xauth      string
	root       xproto.Window
	win        xproto.Window
	files      xproto.Window
	gc         xproto.Gcontext
	wmClass    xproto.Atom
	red        uint
	green      uint
	blue       uint
	lsb        bool
	bpp        int
	fontOK     bool
	closed     bool
	filesOn    bool
	showUp     bool
	rootDir    string
	cwd        string
	entries    []string
	terms      []*exec.Cmd
	keys       map[string]byte
	shiftDown  bool
	shiftExtra bool
	onBrowser  func()
}

func startDesk(display, xauth, rootDir string, onBrowser func(), session bool) (*desk, error) {
	if xauth != "" {
		_ = os.Setenv("XAUTHORITY", xauth)
	}
	waitForWM(display)
	conn, err := xgb.NewConnDisplay(display)
	if err != nil {
		return nil, err
	}
	if err := xtest.Init(conn); err != nil {
		conn.Close()
		return nil, err
	}
	setup := xproto.Setup(conn)
	screen := setup.DefaultScreen(conn)
	if screen.WidthInPixels < Width || screen.HeightInPixels < Height {
		conn.Close()
		return nil, errors.New("screen")
	}
	d := &desk{
		X:         conn,
		display:   display,
		xauth:     xauth,
		root:      screen.Root,
		rootDir:   filepath.Clean(rootDir),
		cwd:       filepath.Clean(rootDir),
		onBrowser: onBrowser,
		keys:      map[string]byte{},
		lsb:       setup.ImageByteOrder == xproto.ImageOrderLSBFirst,
		bpp:       4,
	}
	d.shifts(screen)
	for _, f := range setup.PixmapFormats {
		if f.Depth == screen.RootDepth && f.BitsPerPixel >= 24 {
			d.bpp = int(f.BitsPerPixel / 8)
		}
	}
	if d.bpp != 3 && d.bpp != 4 {
		d.bpp = 4
	}
	d.loadKeys()
	if session {
		go d.loop()
		return d, nil
	}
	classAtom, err := intern(conn, "WM_CLASS")
	if err != nil {
		conn.Close()
		return nil, err
	}
	d.wmClass = classAtom
	win, err := d.makeWindow(screen, 0, 0, Width, Height, d.pix(44, 51, 58))
	if err != nil {
		conn.Close()
		return nil, err
	}
	d.win = win
	files, err := d.makeWindow(screen, filesX, filesY, uint16(filesW), uint16(filesH), d.pix(247, 244, 238))
	if err != nil {
		conn.Close()
		return nil, err
	}
	d.files = files
	if err := d.openFont(); err != nil {
		conn.Close()
		return nil, err
	}
	d.name(d.win, "Desktop")
	d.name(d.files, "Files")
	if err := d.desktopType(d.win); err != nil {
		conn.Close()
		return nil, err
	}
	if err := xproto.MapWindowChecked(conn, d.win).Check(); err != nil {
		conn.Close()
		return nil, err
	}
	d.paintDeskLocked()
	d.syncLocked()
	go d.loop()
	return d, nil
}

func waitForWM(display string) {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := xgb.NewConnDisplay(display)
		if err == nil {
			tree, qerr := xproto.QueryTree(conn, xproto.Setup(conn).DefaultScreen(conn).Root).Reply()
			conn.Close()
			if qerr == nil && tree != nil && len(tree.Children) > 0 {
				return
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func (d *desk) shifts(screen *xproto.ScreenInfo) {
	var red, green, blue uint32
	for _, depth := range screen.AllowedDepths {
		for _, vis := range depth.Visuals {
			if vis.VisualId == screen.RootVisual {
				red, green, blue = vis.RedMask, vis.GreenMask, vis.BlueMask
			}
		}
	}
	d.red, d.green, d.blue = maskShift(red), maskShift(green), maskShift(blue)
	if red == 0 {
		d.red, d.green, d.blue = 16, 8, 0
	}
}

func maskShift(mask uint32) uint {
	n := uint(0)
	for mask != 0 && mask&1 == 0 {
		mask >>= 1
		n++
	}
	return n
}

func (d *desk) pix(r, g, b uint8) uint32 {
	return (uint32(r) << d.red) | (uint32(g) << d.green) | (uint32(b) << d.blue)
}

func intern(conn *xgb.Conn, name string) (xproto.Atom, error) {
	reply, err := xproto.InternAtom(conn, false, uint16(len(name)), name).Reply()
	if err != nil {
		return 0, err
	}
	return reply.Atom, nil
}

func (d *desk) makeWindow(screen *xproto.ScreenInfo, x, y int16, w, h uint16, bg uint32) (xproto.Window, error) {
	id, err := xproto.NewWindowId(d.X)
	if err != nil {
		return 0, err
	}
	err = xproto.CreateWindowChecked(
		d.X, screen.RootDepth, id, screen.Root, x, y, w, h, 0,
		xproto.WindowClassInputOutput, screen.RootVisual,
		xproto.CwBackPixel|xproto.CwEventMask,
		[]uint32{bg, xproto.EventMaskExposure | xproto.EventMaskButtonPress},
	).Check()
	if err != nil {
		return 0, err
	}
	if d.gc == 0 {
		gc, err := xproto.NewGcontextId(d.X)
		if err != nil {
			return 0, err
		}
		err = xproto.CreateGCChecked(d.X, gc, xproto.Drawable(id), xproto.GcForeground|xproto.GcBackground, []uint32{bg, bg}).Check()
		if err != nil {
			return 0, err
		}
		d.gc = gc
	}
	return id, nil
}

func (d *desk) openFont() error {
	font, err := xproto.NewFontId(d.X)
	if err != nil {
		return err
	}
	if err := xproto.OpenFontChecked(d.X, font, 5, "fixed").Check(); err != nil {
		return nil
	}
	d.fontOK = true
	return xproto.ChangeGCChecked(d.X, d.gc, xproto.GcFont, []uint32{uint32(font)}).Check()
}

func (d *desk) name(win xproto.Window, title string) {
	_ = xproto.ChangePropertyChecked(d.X, xproto.PropModeReplace, win, xproto.AtomWmName, xproto.AtomString, 8, uint32(len(title)), []byte(title)).Check()
}

func (d *desk) desktopType(win xproto.Window) error {
	kind, err := intern(d.X, "_NET_WM_WINDOW_TYPE")
	if err != nil {
		return err
	}
	desk, err := intern(d.X, "_NET_WM_WINDOW_TYPE_DESKTOP")
	if err != nil {
		return err
	}
	buf := make([]byte, 4)
	xgb.Put32(buf, uint32(desk))
	return xproto.ChangePropertyChecked(d.X, xproto.PropModeReplace, win, kind, xproto.AtomAtom, 32, 1, buf).Check()
}

func (d *desk) loadKeys() {
	setup := xproto.Setup(d.X)
	min := setup.MinKeycode
	count := int(setup.MaxKeycode - min + 1)
	if count < 1 {
		return
	}
	reply, err := xproto.GetKeyboardMapping(d.X, min, byte(count)).Reply()
	if err != nil || reply.KeysymsPerKeycode == 0 {
		return
	}
	want := map[uint32]string{
		0xff0d: "Enter",
		0xff09: "Tab",
		0xff1b: "Escape",
		0xff08: "Backspace",
		0xff51: "ArrowLeft",
		0xff52: "ArrowUp",
		0xff53: "ArrowRight",
		0xff54: "ArrowDown",
		0xff50: "Home",
		0xff57: "End",
		0xff55: "PageUp",
		0xff56: "PageDown",
		0xffff: "Delete",
		0xffe1: "Shift",
		0x20:   "space",
		0x2d:   "minus",
		0x3d:   "equal",
		0x2e:   "period",
		0x2c:   "comma",
		0x2f:   "slash",
		0x3b:   "semicolon",
		0x27:   "apostrophe",
		0x5c:   "backslash",
		0x60:   "grave",
		0x5b:   "bracketleft",
		0x5d:   "bracketright",
	}
	for c := byte('a'); c <= 'z'; c++ {
		want[uint32(c)] = string(c)
	}
	for c := byte('0'); c <= '9'; c++ {
		want[uint32(c)] = string(c)
	}
	n := int(reply.KeysymsPerKeycode)
	for i := 0; i < count; i++ {
		sym := uint32(reply.Keysyms[i*n])
		name, ok := want[sym]
		if !ok {
			continue
		}
		if _, seen := d.keys[name]; seen {
			continue
		}
		d.keys[name] = byte(min) + byte(i)
	}
}

func (d *desk) loop() {
	for {
		ev, err := d.X.WaitForEvent()
		if ev == nil {
			return
		}
		_ = err
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return
		}
		launch := d.handle(ev)
		d.mu.Unlock()
		if launch && d.onBrowser != nil {
			go d.onBrowser()
		}
	}
}

func (d *desk) handle(ev xgb.Event) bool {
	switch e := ev.(type) {
	case xproto.ExposeEvent:
		if e.Window == d.win {
			d.paintDeskLocked()
		}
		if e.Window == d.files && d.filesOn {
			d.paintFilesLocked()
		}
	case xproto.ButtonPressEvent:
		if e.Detail != 1 {
			return false
		}
		return d.click(e.Event, e.EventX, e.EventY)
	}
	return false
}

func (d *desk) click(win xproto.Window, x, y int16) bool {
	if win == d.win {
		for i := range deskIcons {
			top := iconY0 + int16(i*iconStep)
			if x < iconX || x >= iconX+iconW || y < top || y >= top+iconHit {
				continue
			}
			switch i {
			case 0:
				return true
			case 1:
				d.spawnTerm()
			case 2:
				d.toggleFiles()
			}
			return false
		}
	}
	if win == d.files && d.filesOn {
		if y < 36 && x >= filesW-80 {
			d.filesOn = false
			_ = xproto.UnmapWindowChecked(d.X, d.files).Check()
			return false
		}
		row := int(y-52) / 22
		if row < 0 {
			return false
		}
		if d.showUp {
			if row == 0 {
				d.enter("..")
				return false
			}
			row--
		}
		if row >= 0 && row < len(d.entries) {
			d.enter(strings.TrimSuffix(d.entries[row], "/"))
		}
	}
	return false
}

func (d *desk) toggleFiles() {
	if d.filesOn {
		d.filesOn = false
		_ = xproto.UnmapWindowChecked(d.X, d.files).Check()
		return
	}
	d.cwd = d.rootDir
	d.loadLocked()
	d.filesOn = true
	_ = xproto.MapWindowChecked(d.X, d.files).Check()
	_ = xproto.ConfigureWindowChecked(d.X, d.files, xproto.ConfigWindowStackMode, []uint32{xproto.StackModeAbove}).Check()
	d.paintFilesLocked()
}

func (d *desk) enter(name string) {
	next := d.cwd
	if name == ".." {
		next = filepath.Dir(d.cwd)
	} else {
		next = filepath.Join(d.cwd, name)
	}
	if !insideRoot(d.rootDir, next) {
		return
	}
	if resolved, err := filepath.EvalSymlinks(next); err != nil || !insideRoot(d.rootDir, resolved) {
		return
	}
	info, err := os.Stat(next)
	if err != nil || !info.IsDir() {
		return
	}
	d.cwd = next
	d.loadLocked()
	d.paintFilesLocked()
}

func (d *desk) loadLocked() {
	d.showUp = d.cwd != d.rootDir
	d.entries = nil
	rows, err := os.ReadDir(d.cwd)
	if err != nil {
		return
	}
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		name := row.Name()
		if name == "" || strings.HasPrefix(name, ".") {
			continue
		}
		if row.IsDir() {
			name += "/"
		}
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) > 16 {
		names = names[:16]
	}
	d.entries = names
}

func (d *desk) spawnTerm() {
	bin, err := exec.LookPath("xterm")
	if err != nil {
		bin, err = exec.LookPath("x-terminal-emulator")
		if err != nil {
			return
		}
	}
	cmd := exec.Command(bin, "-geometry", "80x24+220+64")
	cmd.Dir = d.rootDir
	cmd.Env = append(os.Environ(), "DISPLAY="+d.display, "XAUTHORITY="+d.xauth)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return
	}
	d.terms = append(d.terms, cmd)
	go func() { _ = cmd.Wait() }()
}

func (d *desk) paintDeskLocked() {
	d.fg(44, 51, 58)
	_ = xproto.PolyFillRectangleChecked(d.X, xproto.Drawable(d.win), d.gc, []xproto.Rectangle{{
		X: 0, Y: 0, Width: Width, Height: Height,
	}}).Check()
	for i, spec := range deskIcons {
		top := iconY0 + int16(i*iconStep)
		d.fg(spec.tile[0], spec.tile[1], spec.tile[2])
		_ = xproto.PolyFillRectangleChecked(d.X, xproto.Drawable(d.win), d.gc, []xproto.Rectangle{{
			X: iconX, Y: top, Width: uint16(iconW), Height: uint16(iconH),
		}}).Check()
		d.fg(spec.glyph[0], spec.glyph[1], spec.glyph[2])
		_ = xproto.PolyFillRectangleChecked(d.X, xproto.Drawable(d.win), d.gc, []xproto.Rectangle{{
			X: iconX + 16, Y: top + 12, Width: uint16(iconW - 32), Height: uint16(iconH - 24),
		}}).Check()
		d.fg(232, 238, 242)
		d.text(d.win, iconX, top+iconH+16, spec.label)
	}
}

func (d *desk) paintFilesLocked() {
	d.fg(247, 244, 238)
	_ = xproto.PolyFillRectangleChecked(d.X, xproto.Drawable(d.files), d.gc, []xproto.Rectangle{{
		X: 0, Y: 0, Width: uint16(filesW), Height: uint16(filesH),
	}}).Check()
	d.fg(28, 36, 43)
	title := "Files"
	rel, err := filepath.Rel(d.rootDir, d.cwd)
	if err == nil && rel != "." {
		title = "Files  " + rel
	}
	d.text(d.files, 16, 24, title)
	d.text(d.files, filesW-72, 24, "Close")
	y := int16(68)
	if d.showUp {
		d.text(d.files, 16, y, "..")
		y += 22
	}
	if len(d.entries) == 0 && !d.showUp {
		d.text(d.files, 16, y, "This folder is empty.")
	}
	for _, name := range d.entries {
		d.text(d.files, 16, y, name)
		y += 22
	}
}

func (d *desk) fg(r, g, b uint8) {
	_ = xproto.ChangeGCChecked(d.X, d.gc, xproto.GcForeground, []uint32{d.pix(r, g, b)}).Check()
}

func (d *desk) text(win xproto.Window, x, y int16, s string) {
	if !d.fontOK {
		return
	}
	s = latin(s)
	if s == "" {
		return
	}
	_ = xproto.ImageText8Checked(d.X, byte(len(s)), xproto.Drawable(win), d.gc, x, y, s).Check()
}

func latin(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 32 || r > 126 {
			b.WriteByte('?')
		} else {
			b.WriteRune(r)
		}
		if b.Len() >= 48 {
			break
		}
	}
	return b.String()
}

func insideRoot(root, path string) bool {
	root = filepath.Clean(root)
	path = filepath.Clean(path)
	if path == root {
		return true
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (d *desk) syncLocked() {
	_, _ = xproto.GetInputFocus(d.X).Reply()
}

func (d *desk) jpeg() ([]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, errors.New("closed")
	}
	return d.jpegLocked()
}

func (d *desk) jpegLocked() ([]byte, error) {
	reply, err := xproto.GetImage(d.X, xproto.ImageFormatZPixmap, xproto.Drawable(d.root), 0, 0, Width, Height, 0xffffffff).Reply()
	if err != nil {
		return nil, err
	}
	img := image.NewRGBA(image.Rect(0, 0, Width, Height))
	bpp := d.bpp
	if bpp != 3 && bpp != 4 {
		bpp = 4
	}
	stride := Width * bpp
	if len(reply.Data) < Height*stride {
		return nil, errors.New("image")
	}
	for y := 0; y < Height; y++ {
		for x := 0; x < Width; x++ {
			i := y*stride + x*bpp
			r, g, b := reply.Data[i], reply.Data[i+1], reply.Data[i+2]
			if d.lsb {
				b, g, r = reply.Data[i], reply.Data[i+1], reply.Data[i+2]
			}
			img.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 60}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (d *desk) pointer(kind string, x, y int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return errors.New("closed")
	}
	if err := d.fake(xproto.MotionNotify, 0, int16(x), int16(y)); err != nil {
		return err
	}
	switch kind {
	case "down":
		return d.fake(xproto.ButtonPress, 1, 0, 0)
	case "up":
		return d.fake(xproto.ButtonRelease, 1, 0, 0)
	default:
		return nil
	}
}

func (d *desk) press(key string, down bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return errors.New("closed")
	}
	name, shift, ok := ownerChord(key)
	if !ok {
		return nil
	}
	kind := byte(xproto.KeyPress)
	if !down {
		kind = byte(xproto.KeyRelease)
	}
	tap := func(code byte) error {
		if code == 0 {
			return nil
		}
		return d.fake(kind, code, 0, 0)
	}
	if name == "Shift" {
		if down == d.shiftDown {
			return nil
		}
		if err := tap(d.keys["Shift"]); err != nil {
			return err
		}
		d.shiftDown = down
		return nil
	}
	if down {
		if shift && !d.shiftDown {
			if err := tap(d.keys["Shift"]); err != nil {
				return err
			}
			d.shiftExtra = true
		}
		return tap(d.keys[name])
	}
	if err := tap(d.keys[name]); err != nil {
		return err
	}
	if d.shiftExtra {
		d.shiftExtra = false
		return tap(d.keys["Shift"])
	}
	return nil
}

func (d *desk) fake(typ, detail byte, x, y int16) error {
	return xtest.FakeInputChecked(d.X, typ, detail, 0, 0, x, y, 0).Check()
}

// raiseBrowser pulls the browser window above the desktop.
func (d *desk) raiseBrowser() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return false
	}
	tree, err := xproto.QueryTree(d.X, d.root).Reply()
	if err != nil {
		return false
	}
	for _, child := range tree.Children {
		if child == d.win || child == d.files {
			continue
		}
		if d.hasClass(child, "chrom", 0) {
			err = xproto.ConfigureWindowChecked(d.X, child, xproto.ConfigWindowStackMode, []uint32{xproto.StackModeAbove}).Check()
			return err == nil
		}
	}
	return false
}

func (d *desk) hasClass(win xproto.Window, part string, depth int) bool {
	if depth > 3 {
		return false
	}
	prop, err := xproto.GetProperty(d.X, false, win, d.wmClass, xproto.AtomAny, 0, 64).Reply()
	if err == nil && strings.Contains(strings.ToLower(string(prop.Value)), part) {
		return true
	}
	tree, err := xproto.QueryTree(d.X, win).Reply()
	if err != nil {
		return false
	}
	for _, child := range tree.Children {
		if d.hasClass(child, part, depth+1) {
			return true
		}
	}
	return false
}

func (d *desk) Close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	terms := d.terms
	d.terms = nil
	d.mu.Unlock()
	for _, cmd := range terms {
		killGroup(cmd)
	}
	d.X.Close()
}
