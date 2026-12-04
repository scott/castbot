package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"syscall"
	"time"
)

// APIError is a non-success response from the machine API.
type APIError struct {
	Code int
	Text string
}

func (e *APIError) Error() string {
	if e == nil {
		return "machine api error"
	}
	if e.Text == "" {
		return fmt.Sprintf("machine api status %d", e.Code)
	}
	return fmt.Sprintf("machine api status %d: %s", e.Code, e.Text)
}

func apiTransient(err error) bool {
	if err == nil {
		return false
	}
	var api *APIError
	if errors.As(err, &api) {
		switch api.Code {
		case 429, 500, 502, 503, 504:
			return true
		}
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return errors.Is(err, context.DeadlineExceeded)
}

func apiNotFound(err error) bool {
	var api *APIError
	return errors.As(err, &api) && api.Code == 404
}

// GuestTransient reports edge errors worth retrying during machine boot or replace.
func GuestTransient(err error) bool {
	if err == nil {
		return false
	}
	if apiTransient(err) || errors.Is(err, ErrGuestWait) {
		return true
	}
	return false
}

// RetryGuest calls fn until it succeeds, the error is not transient, or ctx ends.
func RetryGuest(ctx context.Context, interval time.Duration, fn func() error) error {
	wait := interval
	if wait <= 0 {
		wait = time.Second
	}
	for {
		err := fn()
		if err == nil || !GuestTransient(err) {
			return err
		}
		if !waitPoll(ctx, wait) {
			return ctx.Err()
		}
		if wait < 8*time.Second {
			wait *= 2
		}
	}
}

func redactedAPI(msg string, secret, token string) string {
	msg = redact(msg, secret, token)
	return strings.Join(strings.Fields(msg), " ")
}
