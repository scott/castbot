package host

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/scott/castbot/internal/desksock"
)

// DialDesktop opens the computer socket on a running guest.
// A bad address or a guest that has no computer returns ErrGuest.
// The token is sent as a header and is not included in the error.
func (m *MicroVM) DialDesktop(ctx context.Context, endpoint, agentToken string) (net.Conn, error) {
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return nil, ErrGuest
	}
	if strings.ContainsAny(m.token, "\r\n") || strings.ContainsAny(agentToken, "\r\n") {
		return nil, ErrGuest
	}
	u := strings.TrimRight(endpoint, "/") + "/castlet/desktop"
	header := http.Header{}
	header.Set("Authorization", "Bearer "+m.token)
	header.Set("X-Cast-Authorization", "Bearer "+agentToken)
	conn, err := desksock.Dial(ctx, u, header)
	if err != nil {
		return nil, ErrGuest
	}
	return conn, nil
}

// HoldDesktop tells the guest whether the person has the pointer.
func (m *MicroVM) HoldDesktop(ctx context.Context, endpoint, agentToken string, held bool) error {
	if err := m.checkEdge(endpoint, agentToken); err != nil {
		return ErrGuest
	}
	body := `{"held":false}`
	if held {
		body = `{"held":true}`
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/castlet/desktop/held", strings.NewReader(body))
	if err != nil {
		return ErrGuest
	}
	m.edgeAuth(req, agentToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.edge.Do(req)
	if err != nil {
		return ErrGuest
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	if resp.StatusCode != http.StatusOK {
		return ErrGuest
	}
	return nil
}
