package desktop

import (
	"bytes"
	"image"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestInsideRoot(t *testing.T) {
	if !insideRoot("/w", "/w") || !insideRoot("/w", "/w/a") || !insideRoot("/w/a/..", "/w") {
		t.Fatal("inside")
	}
	if insideRoot("/w", "/w/../etc") || insideRoot("/w", "/etc") || insideRoot("/w", "/workspace") {
		t.Fatal("outside")
	}
}

func TestDeskShowsBrowserTerminalAndFiles(t *testing.T) {
	if _, err := exec.LookPath("Xvfb"); err != nil {
		t.Skip("no xvfb")
	}
	display, xauth, cmd, err := startXvfb()
	if err != nil {
		t.Fatal(err)
	}
	var wm *exec.Cmd
	if bin, err := exec.LookPath("openbox"); err == nil {
		wm = exec.Command(bin)
		wm.Env = append(os.Environ(), "DISPLAY="+display, "XAUTHORITY="+xauth)
		wm.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := wm.Start(); err != nil {
			wm = nil
		}
	}
	t.Cleanup(func() {
		killGroup(wm)
		killGroup(cmd)
		_ = os.Remove(xauth)
	})
	root, err := os.MkdirTemp("", "castbot-desk-root-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	opened := make(chan struct{}, 1)
	sh, err := startDesk(display, xauth, root, func() { opened <- struct{}{} }, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sh.Close)

	buf, err := sh.jpeg()
	if err != nil {
		t.Fatal(err)
	}
	img := mustJPEG(t, buf)
	if !near(img, 400, 400, 44, 51, 58, 30) {
		r, g, b := at(img, 400, 400)
		t.Fatalf("background %d %d %d", r, g, b)
	}
	if !bluer(img, int(iconX)+8, int(iconY0)+8) {
		r, g, b := at(img, int(iconX)+8, int(iconY0)+8)
		t.Fatalf("browser %d %d %d", r, g, b)
	}
	termY := int(iconY0) + iconStep + 8
	if !greener(img, int(iconX)+8, termY) {
		r, g, b := at(img, int(iconX)+8, termY)
		t.Fatalf("terminal %d %d %d", r, g, b)
	}
	filesY := int(iconY0) + 2*iconStep + 8
	if !warmer(img, int(iconX)+8, filesY) {
		r, g, b := at(img, int(iconX)+8, filesY)
		t.Fatalf("files %d %d %d", r, g, b)
	}
	if sh.keys["Enter"] == 0 {
		t.Fatal("enter key")
	}

	click(t, sh, int(iconX+iconW/2), int(iconY0+iconH/2))
	select {
	case <-opened:
	case <-time.After(2 * time.Second):
		t.Fatal("browser icon")
	}

	click(t, sh, int(iconX+iconW/2), int(iconY0)+2*iconStep+int(iconH/2))
	deadline := time.Now().Add(2 * time.Second)
	for {
		buf, err = sh.jpeg()
		if err != nil {
			t.Fatal(err)
		}
		img = mustJPEG(t, buf)
		r, g, b := at(img, 400, 200)
		if r > 180 && g > 180 && b > 180 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("files window %d %d %d", r, g, b)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func TestXfceDesktopPaints(t *testing.T) {
	if _, err := exec.LookPath("xfce4-session"); err != nil {
		t.Skip("no xfce")
	}
	if _, err := exec.LookPath("dbus-run-session"); err != nil {
		t.Skip("no dbus")
	}
	if _, err := exec.LookPath("Xvfb"); err != nil {
		t.Skip("no xvfb")
	}
	display, xauth, xvfb, err := startXvfb()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	wm, home := startDesktopWM(display, xauth, root, "")
	if wm == nil {
		killGroup(xvfb)
		_ = os.Remove(xauth)
		t.Fatal("session")
	}
	t.Cleanup(func() {
		killGroup(wm)
		killGroup(xvfb)
		_ = os.RemoveAll(home)
		_ = os.Remove(xauth)
	})
	browser, err := os.ReadFile(filepath.Join(home, "Desktop", "browser.desktop"))
	if err != nil || !bytes.Contains(browser, []byte("/launch?name=browser")) {
		t.Fatalf("browser launcher %v", err)
	}
	for _, name := range []string{"terminal.desktop", "files.desktop"} {
		if _, err := os.Stat(filepath.Join(home, "Desktop", name)); err != nil {
			t.Fatal(err)
		}
	}
	sh, err := startDesk(display, xauth, root, func() {}, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sh.Close)
	deadline := time.Now().Add(12 * time.Second)
	for {
		buf, err := sh.jpeg()
		if err != nil {
			t.Fatal(err)
		}
		img := mustJPEG(t, buf)
		r, g, b := at(img, 640, 400)
		if r+g+b > 30 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("desktop stayed black %d %d %d", r, g, b)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func click(t *testing.T, sh *desk, x, y int) {
	t.Helper()
	if err := sh.pointer("move", x, y); err != nil {
		t.Fatal(err)
	}
	if err := sh.pointer("down", x, y); err != nil {
		t.Fatal(err)
	}
	if err := sh.pointer("up", x, y); err != nil {
		t.Fatal(err)
	}
}

func mustJPEG(t *testing.T, buf []byte) image.Image {
	t.Helper()
	if len(buf) < 4 || buf[0] != 0xff || buf[1] != 0xd8 {
		t.Fatalf("jpeg %d", len(buf))
	}
	img, err := jpeg.Decode(bytes.NewReader(buf))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func at(img image.Image, x, y int) (uint32, uint32, uint32) {
	r, g, b, _ := img.At(x, y).RGBA()
	return r >> 8, g >> 8, b >> 8
}

func near(img image.Image, x, y int, r, g, b, slop uint32) bool {
	rr, gg, bb := at(img, x, y)
	return dist(rr, r) <= slop && dist(gg, g) <= slop && dist(bb, b) <= slop
}

func dist(a, b uint32) uint32 {
	if a > b {
		return a - b
	}
	return b - a
}

func bluer(img image.Image, x, y int) bool {
	r, g, b := at(img, x, y)
	return b > r+20 && b > 80 && g > r
}

func greener(img image.Image, x, y int) bool {
	r, g, b := at(img, x, y)
	return g > r+20 && g > b && g > 80
}

func warmer(img image.Image, x, y int) bool {
	r, g, b := at(img, x, y)
	return r > b+20 && r > 120 && g > b
}
