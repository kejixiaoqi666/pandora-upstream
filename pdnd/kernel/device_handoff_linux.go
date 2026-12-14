package kernel

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"runtime"
	"slices"
	"sync"

	"golang.org/x/sys/unix"
)

type deviceBinding struct {
	tracker *onlineDevices
	users   map[int64]deviceShare
}

// BindDevices 在入站配置冻结、新代开始接客前调用。两代都保留本地计数；
// 另一代退出或回滚停止服务后再解绑。调用方仍持有原始 memfd。
func (c *NativeCore) BindDevices(f *os.File, limits map[string]map[int64]int, owner bool) (func(), error) {
	if f == nil {
		return nil, errors.New("缺少设备交接文件")
	}
	// 传递来的 fd 与原 fd 共用 open file description，dup 也不能让 OFD 锁互斥。
	file, err := os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", f.Fd()), os.O_RDWR, 0)
	runtime.KeepAlive(f)
	if err != nil {
		return nil, err
	}
	table := &deviceTable{file: file, owner: owner}
	c.mu.RLock()
	defer c.mu.RUnlock()
	bindings, err := c.bindDeviceTable(table, limits)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return sync.OnceFunc(func() {
		for _, b := range bindings {
			b.tracker.mu.Lock()
			b.tracker.shared = nil
			b.tracker.mu.Unlock()
		}
		_ = file.Close()
	}), nil
}

func (c *NativeCore) bindDeviceTable(t *deviceTable, limits map[string]map[int64]int) ([]deviceBinding, error) {
	// 固定顺序拿本地锁，整张表验证成功才发布，失败不留半绑定的入站。
	var bindings []deviceBinding
	seen := make(map[*onlineDevices]bool)
	h := sha256.New()
	_, _ = fmt.Fprintln(h, "pdnd-devices-v1")
	size := int64(sha256.Size)
	for _, tag := range slices.Sorted(maps.Keys(limits)) {
		if len(limits[tag]) == 0 {
			continue
		}
		in := c.inbounds[tag]
		if in == nil {
			return nil, fmt.Errorf("设备交接找不到入站 %q", tag)
		}
		a, ok := in.adapter.(interface{ deviceTracker() *onlineDevices })
		if !ok || a.deviceTracker() == nil {
			return nil, fmt.Errorf("入站 %q 不支持设备交接", tag)
		}
		d := a.deviceTracker()
		if seen[d] {
			return nil, errors.New("多个入站共用设备表")
		}
		seen[d] = true
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.shared != nil {
			return nil, errors.New("设备表已绑定")
		}
		users := make(map[int64]deviceShare)
		bindings = append(bindings, deviceBinding{d, users})
		for _, id := range slices.Sorted(maps.Keys(limits[tag])) {
			n := limits[tag][id]
			if n <= 0 || n > maxDeviceSlots || len(d.byUser[id]) > n || (!t.owner && len(d.byUser[id]) != 0) {
				return nil, fmt.Errorf("入站 %q 用户 %d 设备上限或占用不支持交接", tag, id)
			}
			_, _ = fmt.Fprintf(h, "%q %d %d\n", tag, id, n)
			users[id] = &deviceRow{table: t, offset: size, limit: n}
			size += int64(2 * n * deviceSlotSize)
		}
	}
	if err := t.prepare(size, h.Sum(nil), bindings); err != nil {
		return nil, err
	}
	for _, b := range bindings {
		b.tracker.shared = b.users
	}
	return bindings, nil
}

const deviceSeals = unix.F_SEAL_SHRINK | unix.F_SEAL_GROW | unix.F_SEAL_SEAL

func (t *deviceTable) prepare(size int64, header []byte, bindings []deviceBinding) error {
	if err := t.lock(); err != nil {
		return err
	}
	defer t.unlock()
	if err := t.setLock(t.role(), unix.F_WRLCK); err != nil {
		return err
	}
	f := t.file
	seals, err := unix.FcntlInt(f.Fd(), unix.F_GET_SEALS, 0)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if t.owner {
		if info.Size() != 0 || seals&deviceSeals != 0 {
			return errors.New("设备交接需要空白可封的 memfd")
		}
		if err := f.Truncate(size); err != nil {
			return err
		}
		if _, err := f.WriteAt(header, 0); err != nil {
			return err
		}
		for _, b := range bindings {
			for id, s := range b.users {
				if ips := b.tracker.byUser[id]; len(ips) > 0 {
					if err := s.(*deviceRow).publish(ips, ""); err != nil {
						return err
					}
				}
			}
		}
		_, err = unix.FcntlInt(f.Fd(), unix.F_ADD_SEALS, deviceSeals)
		return err
	}
	if seals&deviceSeals != deviceSeals || seals&(unix.F_SEAL_WRITE|unix.F_SEAL_FUTURE_WRITE) != 0 || info.Size() != size {
		return errors.New("设备交接表封印或大小不匹配")
	}
	got := make([]byte, len(header))
	if _, err := f.ReadAt(got, 0); err != nil {
		return err
	}
	alive, err := t.peerAlive()
	if err != nil || !alive || !bytes.Equal(got, header) {
		return errors.New("设备交接旧代已退出或名单不匹配")
	}
	return nil
}
