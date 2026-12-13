package host

import (
	"context"
	"net"
)

// DialDesktop opens the computer socket on a running guest.
// A bad address or a guest that has no computer returns ErrGuest.
// The token is sent as a header and is not included in the error.
func (m *MicroVM) DialDesktop(ctx context.Context, endpoint, agentToken string) (net.Conn, error) {
	return m.castlet().DialDesktop(ctx, endpoint, agentToken)
}

// HoldDesktop tells the guest whether the person has the pointer.
func (m *MicroVM) HoldDesktop(ctx context.Context, endpoint, agentToken string, held bool) error {
	return m.castlet().HoldDesktop(ctx, endpoint, agentToken, held)
}
