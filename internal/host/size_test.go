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
	if !SupportsBrowserFor(UnlimitedSize, 8192) || !SupportsDesktopFor(UnlimitedSize, 8192) {
		t.Fatal("8 GiB unlimited should support browser and desktop")
	}
	if !SupportsBrowserFor(UnlimitedSize, 4096) || SupportsDesktopFor(UnlimitedSize, 4096) {
		t.Fatal("4 GiB unlimited should support browser only")
	}
	if SupportsBrowserFor(UnlimitedSize, 2048) {
		t.Fatal("2 GiB unlimited should not support browser")
	}
	if !SupportsBrowserFor(UnlimitedSize, 0) || SupportsDesktopFor(UnlimitedSize, 0) {
		t.Fatal("unknown host unlimited should default to browser-capable only")
	}
	if !SupportsBrowserFor("4:6144", 8192) || SupportsDesktopFor("4:6144", 8192) {
		t.Fatal("6 GiB cap should support browser only")
	}
	if !SupportsDesktopFor("4:8192", 16384) {
		t.Fatal("8 GiB cap on 16 GiB host should support desktop")
	}
}

func TestParseFlexSizeAndFitsHost(t *testing.T) {
	for _, tc := range []struct {
		in     string
		cpu    int
		mem    int
		wantOK bool
	}{
		{"0:0", 0, 0, true},
		{"2:0", 2, 0, true},
		{"0:4096", 0, 4096, true},
		{"4:6144", 4, 6144, true},
		{"1:512", 1, 512, true},
		{"1:256", 0, 0, false},
		{"-1:2048", 0, 0, false},
		{"01:2048", 0, 0, false},
		{"", 0, 0, false},
		{"999:2048", 0, 0, false},
	} {
		cpu, mem, ok := ParseFlexSize(tc.in)
		if ok != tc.wantOK || cpu != tc.cpu || mem != tc.mem {
			t.Errorf("ParseFlexSize(%q) = (%d, %d, %v), want (%d, %d, %v)", tc.in, cpu, mem, ok, tc.cpu, tc.mem, tc.wantOK)
		}
	}
	if !FitsHost(0, 0, 4, 8192) || !FitsHost(4, 8192, 4, 8192) {
		t.Fatal("expected limits within host capacity to fit")
	}
	if FitsHost(8, 8192, 4, 8192) || FitsHost(2, 16384, 4, 8192) {
		t.Fatal("expected limits above host capacity not to fit")
	}
}
