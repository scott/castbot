package connect

import (
	"net/http"
	"testing"
)

func TestClientForDisablesKeepAlivesToPreventTransportLeaks(t *testing.T) {
	c := clientFor("github", "demo-token", nil, false)
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("unexpected transport %T", c.Transport)
	}
	if !tr.DisableKeepAlives {
		t.Fatal("clientFor transport must disable keep-alives to avoid leaking idle sockets")
	}
	if tr.IdleConnTimeout <= 0 {
		t.Fatal("clientFor transport must set a bounded IdleConnTimeout")
	}
}
