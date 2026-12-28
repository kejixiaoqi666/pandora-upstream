//go:build windows

package v6core

import "syscall"

func configureSysProcAttr(attr *syscall.SysProcAttr) {}

func killProcessTree(pid int) {}
