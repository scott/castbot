package host

import "fmt"

// AllowedSize reports whether a create uses a size this host provisions.
// The three pairs are the small, medium, and large machines.
func AllowedSize(cpu, memoryMiB int) bool {
	_, _, ok := ParseSize(fmt.Sprintf("%d:%d", cpu, memoryMiB))
	return ok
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
