package desktop

import (
	"bytes"
	"encoding/binary"
	"os"
	"testing"
)

func TestCreateXAuthPermissionsAndFormat(t *testing.T) {
	path, err := createXAuth(42)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 xauth file, got %o", info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(xauthProto)) {
		t.Fatalf("missing %s entry", xauthProto)
	}
	r := bytes.NewReader(raw)
	entries := 0
	for r.Len() > 0 {
		var family uint16
		if err := binary.Read(r, binary.BigEndian, &family); err != nil {
			t.Fatal(err)
		}
		if family != xauthFamilyLocal && family != xauthFamilyWild {
			t.Fatalf("unexpected family %d", family)
		}
		for i := 0; i < 4; i++ {
			var n uint16
			if err := binary.Read(r, binary.BigEndian, &n); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, n)
			if _, err := r.Read(buf); err != nil {
				t.Fatal(err)
			}
			if i == 1 && string(buf) != "42" {
				t.Fatalf("unexpected display %q", buf)
			}
			if i == 2 && string(buf) != xauthProto {
				t.Fatalf("unexpected proto %q", buf)
			}
			if i == 3 && len(buf) != 16 {
				t.Fatalf("unexpected cookie len %d", len(buf))
			}
		}
		entries++
	}
	if entries == 0 {
		t.Fatal("no xauth entries written")
	}
}

func TestXvfbDoesNotDisableAccessControl(t *testing.T) {
	raw, err := os.ReadFile("chrome.go")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`"-ac"`)) {
		t.Fatal("Xvfb must not be started with -ac")
	}
	if !bytes.Contains(raw, []byte(`"-auth"`)) {
		t.Fatal("Xvfb must be started with -auth")
	}
}
