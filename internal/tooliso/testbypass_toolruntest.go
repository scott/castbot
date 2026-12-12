//go:build linux && toolruntest

package tooliso

import "os"

func init() {
	testBypassHook = func() bool {
		return os.Getenv("CASTBOT_TOOLRUN_TEST") == "1" && os.Getuid() == os.Geteuid() && os.Geteuid() != 0
	}
}
