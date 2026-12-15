package desktop

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeVisionDriver struct {
	fakeDriver
	img []byte
}

func (f *fakeVisionDriver) VisionSnapshot(context.Context) ([]byte, error) {
	return f.img, nil
}

func makeTestJPEG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestVisionSnapshotRefusesClosedAndHeldAndBoundsSize(t *testing.T) {
	s := NewSession()
	d := &fakeVisionDriver{img: makeTestJPEG(t, 1600, 1000, color.RGBA{R: 120, G: 180, B: 220, A: 255})}
	s.UseDriver(d)
	s.SetMemory(func() int { return 4096 })
	s.SetProfile(t.TempDir())
	s.SetDownloads(t.TempDir())

	// Refused while closed.
	res := s.CallVision(context.Background())
	if !res.Error || res.Text != NotOpen || res.ImageB64 != "" {
		t.Fatalf("closed vision = %+v", res)
	}

	// Open session.
	if text, isErr := s.Call(context.Background(), ToolOpen, nil); isErr || text != Opened {
		t.Fatalf("open = %q err=%v", text, isErr)
	}

	// Refused while human holds control (handback).
	s.SetHeld(true)
	res = s.CallVision(context.Background())
	if !res.Error || res.Text != PersonHas || res.ImageB64 != "" {
		t.Fatalf("held vision = %+v", res)
	}
	s.SetHeld(false)

	// Captures and downscales 1600x1000 to <= 1024px wide and <= VisionMaxBytes.
	res = s.CallVision(context.Background())
	if res.Error || res.MimeType != "image/jpeg" || res.ImageB64 == "" {
		t.Fatalf("vision failed: %+v", res)
	}
	raw, err := base64.StdEncoding.DecodeString(res.ImageB64)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > VisionMaxBytes {
		t.Fatalf("vision bytes %d > cap %d", len(raw), VisionMaxBytes)
	}
	img, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() > VisionMaxWidth {
		t.Fatalf("vision width %d > max %d", img.Bounds().Dx(), VisionMaxWidth)
	}
}

func TestHeadlessVisionRedactsPasswordAndOTPAndRestoresDOM(t *testing.T) {
	if FindChrome() == "" {
		t.Skip("chromium not installed")
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><body style="margin:0;background:#ffffff">
<input id="pw" type="password" value="hunter2" style="position:fixed;left:40px;top:40px;width:200px;height:60px;background:#ff0000;border:0">
<input id="otp" type="text" autocomplete="one-time-code" value="123456" style="position:fixed;left:40px;top:140px;width:200px;height:60px;background:#00ff00;border:0">
<div id="safe" style="position:fixed;left:40px;top:240px;width:200px;height:60px;background:#0000ff"></div>
</body></html>`))
	}))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	d, err := launchHeadless(ctx, OpenOpt{
		Profile:   t.TempDir(),
		Downloads: t.TempDir(),
		Mode:      ModeBrowser,
	})
	if err != nil {
		t.Fatalf("launchHeadless: %v", err)
	}
	defer d.Close()

	if err := d.Goto(ctx, ts.URL); err != nil {
		t.Fatalf("Goto: %v", err)
	}
	vd := d.(VisionDriver)
	raw, err := vd.VisionSnapshot(ctx)
	if err != nil {
		t.Fatalf("VisionSnapshot: %v", err)
	}
	img, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("jpeg decode: %v", err)
	}

	// Sample centers of password box (140, 70), OTP box (140, 170), and safe blue box (140, 270).
	checkDark := func(label string, x, y int) {
		t.Helper()
		r, g, b, _ := img.At(x, y).RGBA()
		r8, g8, b8 := r>>8, g>>8, b>>8
		if r8 > 50 || g8 > 50 || b8 > 50 {
			t.Fatalf("%s at (%d,%d) was not redacted dark: rgb=(%d,%d,%d)", label, x, y, r8, g8, b8)
		}
	}
	checkDark("password input", 140, 70)
	checkDark("otp input", 140, 170)

	// Safe blue box must remain visible (blue channel high).
	r, g, b, _ := img.At(140, 270).RGBA()
	if (b>>8) < 180 || (r>>8) > 60 || (g>>8) > 60 {
		t.Fatalf("safe box altered: rgb=(%d,%d,%d)", r>>8, g>>8, b>>8)
	}

	// Verify snapshot still works and redaction layer was cleaned up.
	snap, err := d.Snapshot(ctx)
	if err != nil || !strings.Contains(snap, "password") {
		t.Fatalf("post-capture snapshot = %q err=%v", snap, err)
	}
}
