//go:build !linux

package tooliso

import (
	"fmt"
	"os"
)

func streamFile(roots []string, path string) int {
	fmt.Fprintln(os.Stderr, "path refused")
	return 1
}
