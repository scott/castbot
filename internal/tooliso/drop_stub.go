//go:build !linux

package tooliso

import "errors"

// DropToToolUser is refused off Linux. Commands run on the Linux image.
func DropToToolUser() error { return errors.New("tool user is linux only") }

// RequireToolGroups is refused off Linux.
func RequireToolGroups() error { return errors.New("tool user is linux only") }

// RequireRuntimeStreamAccount is refused off Linux.
func RequireRuntimeStreamAccount() error { return errors.New("runtime user is linux only") }

// DirectRun is false off Linux.
func DirectRun() bool { return false }

// TestBypass is false off Linux.
func TestBypass() bool { return false }
