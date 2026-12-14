//go:build linux

package main

import (
	"errors"
	"os"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/kernel"
	"golang.org/x/sys/unix"
)

func mapQuotas(k *kernel.NativeCore, ts []*tenant, f, devices *os.File, owner bool) (func(), error) {
	users := make(map[string][]int64)
	limits := make(map[string]map[int64]int)
	speeds := make(map[string]map[int64]int)
	size := 0
	for _, t := range ts {
		scope := ""
		if t.view != nil {
			scope = core.TagScopePrefix(t.identity.ServerID())
		}
		users[scope] = t.srv.HandoffUsers()
		d, s := t.srv.HandoffLimits(scope)
		for tag, v := range d {
			limits[tag] = v
		}
		speeds[scope] = s
		size += 8 * len(users[scope])
	}
	quotaSize := size
	size += k.SpeedTableSize(users)
	buckets := k.BandwidthBuckets()
	userSize := size
	size += 8 * len(buckets)
	if size == 0 {
		return func() {}, nil
	}
	if owner {
		if err := f.Truncate(int64(size)); err != nil {
			return nil, err
		}
		if _, err := unix.FcntlInt(f.Fd(), unix.F_ADD_SEALS, unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_SEAL); err != nil {
			return nil, err
		}
	}
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() != int64(size) {
		return nil, errors.New("交接用户名单长度不同")
	}
	data, err := unix.Mmap(int(f.Fd()), 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return nil, err
	}
	detach, err := k.BindQuotas(users, data[:quotaSize], owner)
	if err != nil {
		_ = unix.Munmap(data)
		return nil, err
	}
	stopSpeed, err := k.BindSpeeds(users, speeds, data[quotaSize:userSize], owner)
	if err != nil {
		detach()
		_ = unix.Munmap(data)
		return nil, err
	}
	stopDevices, err := k.BindDevices(devices, limits, owner)
	if err != nil {
		stopSpeed()
		detach()
		_ = unix.Munmap(data)
		return nil, err
	}
	stopBandwidth := kernel.BindBandwidth(buckets, data[userSize:], owner)
	return func() { stopBandwidth(); stopDevices(); stopSpeed(); detach(); _ = unix.Munmap(data) }, nil
}
