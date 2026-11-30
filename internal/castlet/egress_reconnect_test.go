package castlet

import (
	"testing"

	"github.com/scott/castbot/internal/egresscontract"
)

func TestFailureCodeReconnect(t *testing.T) {
	body := []byte(`{"error":"reconnect","message":"provider text"}`)
	if got := failureCode(body); got != "reconnect" {
		t.Fatal(got)
	}
	if got := failureMessage(body); got != egresscontract.Reconnect {
		t.Fatal(got)
	}
	if got := failureCode([]byte(`{"error":"other"}`)); got != "not_connected" {
		t.Fatal(got)
	}
}
