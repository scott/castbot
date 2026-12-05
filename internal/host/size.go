package host

import "fmt"

// LargeSize is 8 vCPU and 16 GiB. The computer is offered only at this size.
const LargeSize = "8:16384"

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
