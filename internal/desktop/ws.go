package desktop

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// wsConn is one websocket. A server conn writes unmasked frames. A client
// conn writes masked frames. Payloads stay in memory and are not logged.
type wsConn struct {
	c    net.Conn
	r    *bufio.Reader
	mask bool
	wmu  sync.Mutex
}

func acceptWS(w http.ResponseWriter, r *http.Request) (*wsConn, error) {
	if !strings.Contains(strings.ToLower(r.Header.Get("Upgrade")), "websocket") {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return nil, errors.New("upgrade")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return nil, errors.New("key")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return nil, errors.New("hijack")
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	sum := sha1.Sum([]byte(key + wsGUID))
	accept := base64.StdEncoding.EncodeToString(sum[:])
	extra := ""
	if auth := strings.TrimSpace(w.Header().Get(HeaderServerAuth)); auth != "" && !strings.ContainsAny(auth, "\r\n") {
		extra = HeaderServerAuth + ": " + auth + "\r\n"
	}
	if _, err := fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n%s\r\n", accept, extra); err != nil {
		conn.Close()
		return nil, err
	}
	return &wsConn{c: conn, r: rw.Reader}, nil
}

func dialWS(ctx context.Context, addr, path string) (*wsConn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		conn.Close()
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(raw[:])
	req := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", path, addr, key)
	if _, err := io.WriteString(conn, req); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	status, err := br.ReadString('\n')
	if err != nil || !strings.Contains(status, "101") {
		conn.Close()
		return nil, errors.New("upgrade")
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			conn.Close()
			return nil, err
		}
		if line == "\r\n" {
			break
		}
	}
	return &wsConn{c: conn, r: br, mask: true}, nil
}

func (w *wsConn) WriteText(p []byte) error   { return w.write(1, p) }
func (w *wsConn) WriteBinary(p []byte) error { return w.write(2, p) }

func (w *wsConn) write(op byte, p []byte) error {
	if len(p) > 1<<21 {
		return errors.New("frame")
	}
	w.wmu.Lock()
	defer w.wmu.Unlock()
	hdr := []byte{0x80 | op}
	n := len(p)
	switch {
	case n < 126:
		hdr = append(hdr, byte(n))
	case n <= 65535:
		hdr = append(hdr, 126, byte(n>>8), byte(n))
	default:
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(n))
		hdr = append(hdr, 127)
		hdr = append(hdr, b[:]...)
	}
	payload := p
	if w.mask {
		var mask [4]byte
		if _, err := rand.Read(mask[:]); err != nil {
			return err
		}
		hdr[1] |= 0x80
		hdr = append(hdr, mask[:]...)
		payload = append([]byte(nil), p...)
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	if _, err := w.c.Write(hdr); err != nil {
		return err
	}
	_, err := w.c.Write(payload)
	return err
}

// Read returns one data frame. Ping is answered. Close is io.EOF.
func (w *wsConn) Read() (byte, []byte, error) {
	for {
		hdr := make([]byte, 2)
		if _, err := io.ReadFull(w.r, hdr); err != nil {
			return 0, nil, err
		}
		op := hdr[0] & 0x0f
		masked := hdr[1]&0x80 != 0
		n := int(hdr[1] & 0x7f)
		switch n {
		case 126:
			b := make([]byte, 2)
			if _, err := io.ReadFull(w.r, b); err != nil {
				return 0, nil, err
			}
			n = int(binary.BigEndian.Uint16(b))
		case 127:
			b := make([]byte, 8)
			if _, err := io.ReadFull(w.r, b); err != nil {
				return 0, nil, err
			}
			if binary.BigEndian.Uint64(b) > 1<<21 {
				return 0, nil, errors.New("frame")
			}
			n = int(binary.BigEndian.Uint64(b))
		}
		if n > 1<<21 {
			return 0, nil, errors.New("frame")
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(w.r, mask[:]); err != nil {
				return 0, nil, err
			}
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(w.r, p); err != nil {
			return 0, nil, err
		}
		if masked {
			for i := range p {
				p[i] ^= mask[i%4]
			}
		}
		switch op {
		case 8:
			return op, p, io.EOF
		case 9:
			_ = w.write(10, p)
			continue
		case 10:
			continue
		default:
			return op, p, nil
		}
	}
}

func (w *wsConn) Close() error {
	if w == nil || w.c == nil {
		return nil
	}
	return w.c.Close()
}
