package host

import (
	"context"
	"errors"
	"net"
	"syscall"
	"testing"
)

func TestAPITransient(t *testing.T) {
	t.Parallel()
	for _, code := range []int{429, 500, 502, 503, 504} {
		if !apiTransient(&APIError{Code: code}) {
			t.Fatalf("want transient status %d", code)
		}
	}
	if apiTransient(&APIError{Code: 404}) || apiTransient(&APIError{Code: 400}) {
		t.Fatal("permanent api status treated as transient")
	}
	timeout := net.Error((*net.DNSError)(nil))
	_ = timeout
	var dn net.DNSError
	dn.IsTimeout = true
	if !apiTransient(&dn) {
		t.Fatal("want timeout dns error transient")
	}
	if !apiTransient(syscall.ECONNREFUSED) || !apiTransient(context.DeadlineExceeded) {
		t.Fatal("want network blips transient")
	}
	if apiTransient(errors.New("machine api status 404")) {
		t.Fatal("untyped 404 should not count as transient")
	}
}

func TestAPINotFound(t *testing.T) {
	t.Parallel()
	if !apiNotFound(&APIError{Code: 404}) {
		t.Fatal("want 404 not found")
	}
	if apiNotFound(&APIError{Code: 500}) {
		t.Fatal("500 is not missing")
	}
}
