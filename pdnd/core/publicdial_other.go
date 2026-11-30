//go:build !linux

package core

import "net/netip"

// localRoutePrefixes 在 Linux 以外不读路由表，本机集合只有网卡地址（见 publicdial_linux.go）。
func localRoutePrefixes() ([]netip.Prefix, error) { return nil, nil }
