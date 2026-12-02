package fwhelper

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// unshareNet 让当前线程进入新的网络命名空间；setNetns 切回 fd 指向的网络命名空间（都只有 Linux 有）。
func unshareNet() error { return syscall.Unshare(syscall.CLONE_NEWNET) }

func setNetns(fd int) error { return unix.Setns(fd, unix.CLONE_NEWNET) }
