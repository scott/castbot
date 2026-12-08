//go:build linux

package tooliso

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"time"
)

// streamAsTool asks the tool account to stream one absolute path.
// root is the only directory the read may stay inside. A missing tool
// server returns an error and does not follow a symlink.
func streamAsTool(path, root string) (io.ReadCloser, error) {
	if path == "" || root == "" {
		return nil, ErrPath
	}
	conn, err := net.DialTimeout("unix", ToolSock(), 2*time.Second)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(toolRequest{
		Argv: []string{"stream", path},
		Env: []string{
			"CAST_AGENT_DIR=" + root,
			"CASTBOT_READ_ROOTS=" + root,
		},
		File: true,
	})
	if err != nil {
		conn.Close()
		return nil, ErrPath
	}
	raw = append(raw, '\n')
	if _, err := conn.Write(raw); err != nil {
		conn.Close()
		return nil, err
	}
	return &streamBody{conn: conn, br: bufio.NewReaderSize(conn, 64<<10)}, nil
}

type streamBody struct {
	conn net.Conn
	br   *bufio.Reader
	buf  []byte
	err  error
}

func (s *streamBody) Read(p []byte) (int, error) {
	for len(s.buf) == 0 {
		if s.err != nil {
			return 0, s.err
		}
		kind, payload, err := readFrame(s.br)
		if err != nil {
			s.err = err
			return 0, err
		}
		switch kind {
		case frameOut:
			s.buf = append([]byte(nil), payload...)
		case frameErr:
		case frameExit:
			code := 126
			if len(payload) == 4 {
				code = int(binary.BigEndian.Uint32(payload))
			}
			if code != 0 {
				s.err = ErrPath
			} else {
				s.err = io.EOF
			}
		default:
			s.err = ErrPath
			return 0, s.err
		}
	}
	n := copy(p, s.buf)
	s.buf = s.buf[n:]
	return n, nil
}

func (s *streamBody) Close() error {
	return s.conn.Close()
}

// streamFile copies one regular file to stdout. The caller is the tool account.
// A symlink is not followed and a path outside the roots is refused.
func streamFile(roots []string, path string) int {
	root, rel, err := splitRoot(roots, path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "path refused")
		return 1
	}
	file, err := openLocal(root, rel)
	if err != nil {
		fmt.Fprintln(os.Stderr, "path refused")
		return 1
	}
	defer file.Close()
	if _, err := io.Copy(os.Stdout, file); err != nil {
		return 1
	}
	return 0
}
