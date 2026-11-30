package host

import (
	"strings"
	"testing"
)

func TestMachineNameUsesAgentSlugAndShortID(t *testing.T) {
	got := MachineName("Atlas Ledger", "AbCdEf12-3456-7890-AbCd-Ef1234567890")
	want := "castbot-atlas-ledger-abcdef12"
	if got != want {
		t.Fatalf("MachineName = %q, want %q", got, want)
	}
}

func TestMachineNameFallsBackWithoutDisplayName(t *testing.T) {
	got := MachineName("", "agent-99")
	if got != "castbot-agent-agent-99" {
		t.Fatalf("MachineName = %q", got)
	}
}

func TestMachineNameTrimsLongNames(t *testing.T) {
	long := strings.Repeat("a", 60)
	got := MachineName(long, "id12345678")
	if len(got) > 63 {
		t.Fatalf("len %d name %q", len(got), got)
	}
	if !strings.HasPrefix(got, "castbot-") || !strings.HasSuffix(got, "-id123456") {
		t.Fatalf("shape %q", got)
	}
}
