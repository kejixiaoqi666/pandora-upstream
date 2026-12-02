//go:build !linux

package fwhelper

import "errors"

// 非 Linux 没有网络命名空间；inNetns 在这些平台上先跳过，走不到这里，只为跨平台 vet 能编译。
var errNoNetns = errors.New("网络命名空间只有 Linux 有")

func unshareNet() error { return errNoNetns }

func setNetns(int) error { return errNoNetns }
