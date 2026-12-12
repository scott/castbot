package desktop

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"os"
	"strconv"
)

const (
	xauthFamilyLocal uint16 = 256
	xauthFamilyWild  uint16 = 65535
	xauthProto              = "MIT-MAGIC-COOKIE-1"
)

// createXAuth creates a mode 0600 Xauthority file containing a random
// MIT-MAGIC-COOKIE-1 entry for displayNum.
func createXAuth(displayNum int) (string, error) {
	cookie := make([]byte, 16)
	if _, err := rand.Read(cookie); err != nil {
		return "", err
	}
	host, _ := os.Hostname()
	disp := strconv.Itoa(displayNum)

	var buf bytes.Buffer
	if host != "" {
		writeXAuthEntry(&buf, xauthFamilyLocal, []byte(host), []byte(disp), []byte(xauthProto), cookie)
	}
	writeXAuthEntry(&buf, xauthFamilyWild, nil, []byte(disp), []byte(xauthProto), cookie)

	f, err := os.CreateTemp("", "castbot-xauth-*")
	if err != nil {
		return "", err
	}
	path := f.Name()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func writeXAuthEntry(buf *bytes.Buffer, family uint16, addr, disp, name, data []byte) {
	_ = binary.Write(buf, binary.BigEndian, family)
	writeXAuthBytes(buf, addr)
	writeXAuthBytes(buf, disp)
	writeXAuthBytes(buf, name)
	writeXAuthBytes(buf, data)
}

func writeXAuthBytes(buf *bytes.Buffer, b []byte) {
	_ = binary.Write(buf, binary.BigEndian, uint16(len(b)))
	_, _ = buf.Write(b)
}
