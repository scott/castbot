// Package desksock is the websocket splice between the owner's browser
// and one agent's computer. It does not log frames or keystrokes.
package desksock

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// UpgradeRequested reports a websocket handshake with a key.
func UpgradeRequested(r *http.Request) bool {
	if r == nil {
		return false
	}
	if AcceptKey(r.Header.Get("Sec-WebSocket-Key")) == "" {
		return false
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Upgrade")), "websocket")
}

// AcceptKey is the Sec-WebSocket-Accept value for a client key.
func AcceptKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	sum := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// Dial completes a websocket handshake and returns the connection.
// Reads include any bytes the handshake buffered. Writes are raw frames.
func Dial(ctx context.Context, rawURL string, header http.Header) (net.Conn, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("address")
	}
	addr := u.Host
	if _, _, err := net.SplitHostPort(addr); err != nil {
		port := "80"
		if u.Scheme == "https" {
			port = "443"
		}
		addr = net.JoinHostPort(u.Hostname(), port)
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	if u.Scheme == "https" {
		tc := tls.Client(conn, &tls.Config{ServerName: u.Hostname()})
		if err := tc.HandshakeContext(ctx); err != nil {
			conn.Close()
			return nil, err
		}
		conn = tc
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		conn.Close()
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(nonce[:])
	var buf strings.Builder
	fmt.Fprintf(&buf, "GET %s HTTP/1.1\r\n", u.RequestURI())
	fmt.Fprintf(&buf, "Host: %s\r\n", u.Host)
	buf.WriteString("Upgrade: websocket\r\nConnection: Upgrade\r\n")
	fmt.Fprintf(&buf, "Sec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n", key)
	for name, vals := range header {
		for _, v := range vals {
			if strings.ContainsAny(name, "\r\n") || strings.ContainsAny(v, "\r\n") {
				conn.Close()
				return nil, errors.New("header")
			}
			fmt.Fprintf(&buf, "%s: %s\r\n", name, v)
		}
	}
	buf.WriteString("\r\n")
	if _, err := io.WriteString(conn, buf.String()); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	status, err := br.ReadString('\n')
	if err != nil || !strings.Contains(status, " 101 ") {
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
	return preface{Conn: conn, r: br}, nil
}

// Hijack writes the 101 response and returns a conn whose reads include
// anything the server already buffered.
func Hijack(w http.ResponseWriter, r *http.Request) (net.Conn, error) {
	key := AcceptKey(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" || !strings.Contains(strings.ToLower(r.Header.Get("Upgrade")), "websocket") {
		return nil, errors.New("upgrade")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, errors.New("upgrade")
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	if _, err := fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", key); err != nil {
		conn.Close()
		return nil, err
	}
	return preface{Conn: conn, r: rw.Reader}, nil
}

// Splice copies bytes both ways until one side stops, then closes both.
func Splice(a, b net.Conn) {
	defer a.Close()
	defer b.Close()
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(a, b)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(b, a)
		done <- struct{}{}
	}()
	<-done
}

type preface struct {
	net.Conn
	r io.Reader
}

func (p preface) Read(b []byte) (int, error) { return p.r.Read(b) }
