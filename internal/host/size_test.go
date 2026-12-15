package host

import "testing"

func TestParseSize(t *testing.T) {
	cpu, mem, ok := ParseSize("2:4096")
	if !ok || cpu != 2 || mem != 4096 {
		t.Fatalf("medium %d %d %v", cpu, mem, ok)
	}
	cpu, mem, ok = ParseSize("8:16384")
	if !ok || cpu != 8 || mem != 16384 {
		t.Fatalf("large %d %d %v", cpu, mem, ok)
	}
	if _, _, ok := ParseSize(""); ok {
		t.Fatal("empty size was accepted")
	}
	if _, _, ok := ParseSize("4:8192"); ok {
		t.Fatal("unknown size was accepted")
	}
	if !AllowedSize(1, 2048) || !AllowedSize(2, 4096) || !AllowedSize(8, 16384) {
		t.Fatal("known sizes were refused")
	}
	if AllowedSize(4, 8192) {
		t.Fatal("unknown size was allowed")
	}
	if !Larger("1:2048", "2:4096") || !Larger("", LargeSize) || !Larger("2:4096", LargeSize) {
		t.Fatal("upgrade was refused")
	}
	if Larger(LargeSize, "2:4096") || Larger("2:4096", "1:2048") || Larger("1:2048", "4:8192") {
		t.Fatal("a smaller or unknown size was treated as an upgrade")
	}
}

func TestValidateSpecSizes(t *testing.T) {
	spec := testSpec("bootstrap-secret")
	if err := validateSpec(spec); err != nil {
		t.Fatal(err)
	}
	spec.CPU, spec.MemoryMiB = 2, 4096
	if err := validateSpec(spec); err != nil {
		t.Fatal(err)
	}
	spec.CPU, spec.MemoryMiB = 8, 16384
	if err := validateSpec(spec); err != nil {
		t.Fatal(err)
	}
	spec.CPU, spec.MemoryMiB = 4, 8192
	if err := validateSpec(spec); err == nil {
		t.Fatal("unknown size was accepted")
	}
}

func TestSizeSupportsBrowserAndDesktop(t *testing.T) {
	if SupportsBrowser(SmallSize) || !SupportsBrowser(MediumSize) || !SupportsBrowser(LargeSize) {
		t.Fatal("SupportsBrowser mismatch")
	}
	if SupportsDesktop(SmallSize) || SupportsDesktop(MediumSize) || !SupportsDesktop(LargeSize) {
		t.Fatal("SupportsDesktop mismatch")
	}
}
