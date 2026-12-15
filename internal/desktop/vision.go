package desktop

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/jpeg"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

const (
	// VisionMaxWidth caps the returned snapshot width in pixels.
	VisionMaxWidth = 1024
	// VisionMaxBytes caps the raw JPEG payload at 250 KiB before base64 encoding.
	VisionMaxBytes = 250 << 10
	// VisionResponseCap bounds the JSON response on /call for vision snapshots.
	VisionResponseCap = 512 << 10
)

// VisionDriver is optionally implemented by browser drivers that can capture a
// DOM-redacted screenshot of the active page.
type VisionDriver interface {
	VisionSnapshot(ctx context.Context) ([]byte, error)
}

// VisionResult is the structured tool reply for desktop_vision_snapshot.
// ImageB64 is never logged.
type VisionResult struct {
	Text     string `json:"text"`
	ImageB64 string `json:"image_b64,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
	Error    bool   `json:"error"`
}

// redactBeginJS overlays opaque dark boxes over password, OTP, payment,
// data-cast-redact elements, and secret-shaped text ranges before capture.
const redactBeginJS = `(() => {
  const existing = document.querySelector('[data-cast-redact-layer="1"]');
  if (existing) existing.remove();
  const layer = document.createElement('div');
  layer.setAttribute('data-cast-redact-layer', '1');
  layer.style.cssText = 'position:fixed;inset:0;z-index:2147483647;pointer-events:none;';
  const maskRect = (r) => {
    if (!r || r.width < 1 || r.height < 1) return;
    const box = document.createElement('div');
    box.style.cssText = 'position:fixed;background:#111111;border-radius:2px;' +
      'left:' + Math.max(0, Math.floor(r.left - 2)) + 'px;' +
      'top:' + Math.max(0, Math.floor(r.top - 2)) + 'px;' +
      'width:' + Math.ceil(r.width + 4) + 'px;' +
      'height:' + Math.ceil(r.height + 4) + 'px;';
    layer.appendChild(box);
  };
  const sel = [
    'input[type="password"]',
    'input[autocomplete*="password" i]',
    'input[autocomplete="one-time-code" i]',
    'input[autocomplete^="cc-" i]',
    'input[name*="pass" i]',
    'input[name*="secret" i]',
    'input[name*="token" i]',
    'input[name*="otp" i]',
    'input[name*="cvv" i]',
    'input[name*="card" i]',
    '[data-cast-redact]'
  ].join(',');
  for (const el of document.querySelectorAll(sel)) {
    const st = getComputedStyle(el);
    if (st.display === 'none' || st.visibility === 'hidden') continue;
    maskRect(el.getBoundingClientRect());
  }
  const secretRe = /(?:ghp_|github_pat_|gho_|dop_v1_|doo_|sk-[A-Za-z0-9]|AKIA[0-9A-Z]{8}|xox[bp]-|AIza[0-9A-Za-z_-]{10}|-----BEGIN [A-Z ]*PRIVATE KEY-----|\b\d{4}[ -]?\d{4}[ -]?\d{4}[ -]?\d{4}\b)/g;
  if (document.body && document.createTreeWalker) {
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    let node;
    let scanned = 0;
    while ((node = walker.nextNode()) && scanned < 2000) {
      scanned++;
      const txt = node.nodeValue || '';
      if (txt.length < 8) continue;
      secretRe.lastIndex = 0;
      let m;
      while ((m = secretRe.exec(txt)) !== null) {
        try {
          const range = document.createRange();
          range.setStart(node, m.index);
          range.setEnd(node, m.index + m[0].length);
          for (const rect of range.getClientRects()) {
            maskRect(rect);
          }
        } catch (_) {}
      }
    }
  }
  (document.documentElement || document.body).appendChild(layer);
  return true;
})()`

const redactEndJS = `(() => {
  const layer = document.querySelector('[data-cast-redact-layer="1"]');
  if (layer) layer.remove();
  return true;
})()`

func captureRedactedCDP(runFn func(context.Context, ...chromedp.Action) error, ctx context.Context) ([]byte, error) {
	if err := runFn(ctx, chromedp.Evaluate(redactBeginJS, nil)); err != nil {
		return nil, err
	}
	defer func() {
		_ = runFn(context.Background(), chromedp.Evaluate(redactEndJS, nil))
	}()
	var raw []byte
	err := runFn(ctx, chromedp.ActionFunc(func(c context.Context) error {
		var cerr error
		raw, cerr = page.CaptureScreenshot().
			WithFormat(page.CaptureScreenshotFormatJpeg).
			WithQuality(68).
			Do(c)
		return cerr
	}))
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// VisionSnapshot captures a DOM-redacted viewport JPEG on the headed driver.
func (c *chromeDriver) VisionSnapshot(ctx context.Context) ([]byte, error) {
	if err := c.ensureChrome(ctx); err != nil {
		return nil, err
	}
	return captureRedactedCDP(c.run, ctx)
}

// VisionSnapshot captures a DOM-redacted viewport JPEG on the headless driver.
func (h *headlessDriver) VisionSnapshot(ctx context.Context) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return captureRedactedCDP(h.run, ctx)
}

// CallVision executes desktop_vision_snapshot. It refuses while the human holds
// control (held == true) or when the browser is not open, and enforces strict
// width and byte caps on the returned JPEG.
func (s *Session) CallVision(ctx context.Context) VisionResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.opened || s.driver == nil {
		return VisionResult{Text: NotOpen, Error: true}
	}
	if s.held {
		return VisionResult{Text: PersonHas, Error: true}
	}
	vd, ok := s.driver.(VisionDriver)
	if !ok {
		return VisionResult{Text: CouldNot, Error: true}
	}
	raw, err := vd.VisionSnapshot(ctx)
	if err != nil {
		text, isErr := speak(err)
		return VisionResult{Text: text, Error: isErr}
	}
	bounded, w, h, err := boundVisionJPEG(raw)
	if err != nil {
		return VisionResult{Text: CouldNot, Error: true}
	}
	return VisionResult{
		Text:     fmt.Sprintf("Redacted vision snapshot (%dx%d JPEG, %d bytes). Password, OTP, and secret-shaped fields were masked.", w, h, len(bounded)),
		ImageB64: base64.StdEncoding.EncodeToString(bounded),
		MimeType: "image/jpeg",
		Error:    false,
	}
}

func boundVisionJPEG(raw []byte) ([]byte, int, int, error) {
	if len(raw) == 0 {
		return nil, 0, 0, errors.New("empty image")
	}
	img, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, 0, 0, err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, 0, 0, errors.New("bad bounds")
	}
	if w > VisionMaxWidth {
		nh := h * VisionMaxWidth / w
		if nh < 1 {
			nh = 1
		}
		img = scaleDownNearest(img, VisionMaxWidth, nh)
		w, h = VisionMaxWidth, nh
	} else if len(raw) <= VisionMaxBytes {
		return raw, w, h, nil
	}

	for attempt := 0; attempt < 3; attempt++ {
		for _, q := range []int{68, 55, 42, 30} {
			var out bytes.Buffer
			if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: q}); err != nil {
				return nil, 0, 0, err
			}
			if out.Len() <= VisionMaxBytes {
				return out.Bytes(), w, h, nil
			}
		}
		nw := w * 3 / 4
		nh := h * 3 / 4
		if nw < 160 || nh < 120 {
			break
		}
		img = scaleDownNearest(img, nw, nh)
		w, h = nw, nh
	}
	return nil, 0, 0, errors.New("image exceeds size cap")
}

func scaleDownNearest(src image.Image, dstW, dstH int) *image.RGBA {
	sb := src.Bounds()
	srcW, srcH := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	for y := 0; y < dstH; y++ {
		sy := sb.Min.Y + y*srcH/dstH
		for x := 0; x < dstW; x++ {
			sx := sb.Min.X + x*srcW/dstW
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst
}
