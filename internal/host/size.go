package host

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	// SmallSize is 1 vCPU and 2 GiB. No browser or computer is offered at this size.
	SmallSize = "1:2048"
	// MediumSize is 2 vCPU and 4 GiB. Offers the lightweight headless browser tier.
	MediumSize = "2:4096"
	// LargeSize is 8 vCPU and 16 GiB. Offers the full computer desktop.
	LargeSize = "8:16384"
	// UnlimitedSize removes CPU and memory caps on flexible hosts (Docker shared host).
	UnlimitedSize = "0:0"

	// MinFlexMemoryMiB is the smallest non-zero memory cap for flexible hosts.
	MinFlexMemoryMiB = 512
	// MaxFlexCPU is the largest CPU cap accepted for flexible hosts.
	MaxFlexCPU = 256
	// MaxFlexMemoryMiB is the largest memory cap accepted for flexible hosts (1 TiB).
	MaxFlexMemoryMiB = 1048576

	// MinBrowserMemoryMiB matches internal/desktop.MinBrowserMemoryMiB.
	MinBrowserMemoryMiB = 3072
	// MinDesktopMemoryMiB matches internal/desktop.MinMemoryMiB.
	MinDesktopMemoryMiB = 8192
)

// SupportsBrowser reports whether size can run the browser (Medium headless or Large desktop).
func SupportsBrowser(size string) bool {
	return SupportsBrowserFor(size, 0)
}

// SupportsDesktop reports whether size can run the full X11 desktop computer.
func SupportsDesktop(size string) bool {
	return SupportsDesktopFor(size, 0)
}

// SupportsBrowserFor reports whether size on a host with hostMemoryMiB (0 if unknown)
// has enough effective memory to run the headless browser.
func SupportsBrowserFor(size string, hostMemoryMiB int) bool {
	eff, unknownUnlimited := effectiveMemoryMiB(size, hostMemoryMiB)
	if unknownUnlimited {
		return true
	}
	return eff >= MinBrowserMemoryMiB
}

// SupportsDesktopFor reports whether size on a host with hostMemoryMiB (0 if unknown)
// has enough effective memory to run the full X11 desktop computer.
func SupportsDesktopFor(size string, hostMemoryMiB int) bool {
	eff, unknownUnlimited := effectiveMemoryMiB(size, hostMemoryMiB)
	if unknownUnlimited {
		return false
	}
	return eff >= MinDesktopMemoryMiB
}

func effectiveMemoryMiB(size string, hostMemoryMiB int) (memMiB int, unknownUnlimited bool) {
	_, mem, ok := ParseFlexSize(size)
	if !ok {
		return DefaultMemoryMiB, false
	}
	if mem == 0 {
		if hostMemoryMiB <= 0 {
			return 0, true
		}
		return hostMemoryMiB, false
	}
	if hostMemoryMiB > 0 && mem > hostMemoryMiB {
		return hostMemoryMiB, false
	}
	return mem, false
}

// AllowedSize reports whether a create uses a size the MicroVM host provisions.
// The three pairs are the small, medium, and large machines.
func AllowedSize(cpu, memoryMiB int) bool {
	_, _, ok := ParseSize(fmt.Sprintf("%d:%d", cpu, memoryMiB))
	return ok
}

// Larger reports whether next is a bigger provisioned MicroVM size than current.
// An empty or unknown current size counts as the small machine.
func Larger(current, next string) bool {
	if _, _, ok := ParseSize(next); !ok {
		return false
	}
	return sizeRank(next) > sizeRank(current)
}

func sizeRank(size string) int {
	switch size {
	case "2:4096":
		return 2
	case LargeSize:
		return 3
	default:
		return 1
	}
}

// ParseSize reads a fixed MicroVM agents.size value.
// An empty or unknown value is not ok. Callers then use the small machine.
func ParseSize(size string) (cpu, memoryMiB int, ok bool) {
	switch size {
	case "1:2048":
		return 1, 2048, true
	case "2:4096":
		return 2, 4096, true
	case "8:16384":
		return 8, 16384, true
	default:
		return 0, 0, false
	}
}

// ParseFlexSize reads a flexible "cpu:memoryMiB" size value.
// Zero for cpu or memoryMiB means unlimited (shared host resources).
func ParseFlexSize(size string) (cpu, memoryMiB int, ok bool) {
	size = strings.TrimSpace(size)
	parts := strings.Split(size, ":")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return 0, 0, false
	}
	c, err := strconv.Atoi(parts[0])
	if err != nil || c < 0 || c > MaxFlexCPU || strconv.Itoa(c) != parts[0] {
		return 0, 0, false
	}
	m, err := strconv.Atoi(parts[1])
	if err != nil || m < 0 || m > MaxFlexMemoryMiB || strconv.Itoa(m) != parts[1] {
		return 0, 0, false
	}
	if m > 0 && m < MinFlexMemoryMiB {
		return 0, 0, false
	}
	return c, m, true
}

// FormatSize formats a CPU and memory MiB pair into the stored size string.
func FormatSize(cpu, memoryMiB int) string {
	return fmt.Sprintf("%d:%d", cpu, memoryMiB)
}

// FitsHost reports whether cpu and memoryMiB fit within host limits.
// A zero limit on either the request (unlimited) or the host (unknown) fits.
func FitsHost(cpu, memoryMiB, hostCPU, hostMemoryMiB int) bool {
	if hostCPU > 0 && cpu > hostCPU {
		return false
	}
	if hostMemoryMiB > 0 && memoryMiB > hostMemoryMiB {
		return false
	}
	return true
}
