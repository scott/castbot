package connect

import (
	"net/http"
	"testing"
)

func TestClientForReusesSharedTransportToPreventLeaks(t *testing.T) {
	c1 := clientFor("github", "demo-token", nil, false)
	c2 := clientFor("slack", "demo-token-2", nil, false)
	tr1, ok := c1.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("unexpected transport %T", c1.Transport)
	}
	tr2, ok := c2.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("unexpected transport %T", c2.Transport)
	}
	if tr1 != tr2 || tr1 != sharedProxyTransport {
		t.Fatal("clientFor must reuse the shared pooled transport when no custom Dial is supplied")
	}
	if tr1.MaxIdleConns <= 0 || tr1.MaxIdleConnsPerHost <= 0 || tr1.IdleConnTimeout <= 0 {
		t.Fatal("shared transport must set bounded idle pool limits and IdleConnTimeout")
	}
}
