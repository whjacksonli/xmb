//go:build windows

package sys

import "syscall"

var SIGUSR1 = syscall.Signal(0)
