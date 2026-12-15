package host

import "fmt"

const (
	// SmallSize is 1 vCPU and 2 GiB. No browser or computer is offered at this size.
	SmallSize = "1:2048"
	// MediumSize is 2 vCPU and 4 GiB. Offers the lightweight headless browser tier.
	MediumSize = "2:4096"
	// LargeSize is 8 vCPU and 16 GiB. Offers the full computer desktop.
	LargeSize = "8:16384"
)

// SupportsBrowser reports whether size can run the browser (Medium headless or Large desktop).
func SupportsBrowser(size string) bool {
	return size == MediumSize || size == LargeSize
}

// SupportsDesktop reports whether size can run the full X11 desktop computer.
func SupportsDesktop(size string) bool {
	return size == LargeSize
}

// AllowedSize reports whether a create uses a size this host provisions.
// The three pairs are the small, medium, and large machines.
func AllowedSize(cpu, memoryMiB int) bool {
	_, _, ok := ParseSize(fmt.Sprintf("%d:%d", cpu, memoryMiB))
	return ok
}

// Larger reports whether next is a bigger provisioned size than current.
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

// ParseSize reads a stored agents.size value.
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
