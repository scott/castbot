package desktop

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
)

// fakeDriver is the browser the protocol tests use. It does not start a display.
type fakeDriver struct {
	opens        int
	clicks       []string
	typed        []string
	keys         []string
	gone         bool
	framesBroken bool
}

func (f *fakeDriver) Open(context.Context, OpenOpt) error {
	f.opens++
	return nil
}

func (f *fakeDriver) Goto(context.Context, string) error { return nil }

func (f *fakeDriver) Snapshot(context.Context) (string, error) {
	return "[e1] button \"Submit\"\n[e2] textbox \"Email\"", nil
}

func (f *fakeDriver) Click(_ context.Context, ref string) error {
	if ref != "e1" && ref != "e2" {
		return errMissingRef
	}
	f.clicks = append(f.clicks, ref)
	return nil
}

func (f *fakeDriver) Type(_ context.Context, ref, _ string) error {
	if ref != "e1" && ref != "e2" {
		return errMissingRef
	}
	f.typed = append(f.typed, ref)
	return nil
}

func (f *fakeDriver) Key(_ context.Context, key string) error {
	f.keys = append(f.keys, key)
	return nil
}

func (f *fakeDriver) Scroll(context.Context, int) error { return nil }

func (f *fakeDriver) Frame(context.Context) ([]byte, error) {
	if f.framesBroken {
		return nil, errors.New("frame")
	}
	return tinyJPEG(), nil
}

func (f *fakeDriver) Pointer(context.Context, string, int, int) error { return nil }

func (f *fakeDriver) Press(context.Context, string, bool) error { return nil }

func (f *fakeDriver) Close() { f.gone = true }

func tinyJPEG() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 60})
	return buf.Bytes()
}
