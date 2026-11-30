package egresscontract

import "testing"

func TestSafeMessageReconnect(t *testing.T) {
	if SafeMessage("reconnect") != Reconnect {
		t.Fatal(SafeMessage("reconnect"))
	}
	if Reconnect != "This connection needs to be connected again." {
		t.Fatal(Reconnect)
	}
	if SafeMessage("nope") != Rejected {
		t.Fatal("default")
	}
	if KnownSecretResult("reconnect") {
		t.Fatal("result code")
	}
}
