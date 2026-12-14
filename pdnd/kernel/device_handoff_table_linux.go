package kernel

import (
	"errors"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// 每代只写自己的半行，读对方时按设备键取并集。OFD 锁随进程退出而释放：
// 0 号字节串行化读改写，1、2 号字节标记两代存活。进程写到一半退出，
// 幸存者也不会再读这一半。进程挂起则有界等待后拒绝，不退回本地放行。
type deviceTable struct {
	mu    sync.Mutex
	file  *os.File
	owner bool
}

func (t *deviceTable) role() int64 {
	if t.owner {
		return 1
	}
	return 2
}

func (t *deviceTable) setLock(pos int64, kind int16) error {
	l := unix.Flock_t{Type: kind, Start: pos, Len: 1}
	for {
		err := unix.FcntlFlock(t.file.Fd(), unix.F_OFD_SETLK, &l)
		if err != unix.EINTR {
			return err
		}
	}
}

func (t *deviceTable) peerAlive() (bool, error) {
	l := unix.Flock_t{Type: unix.F_WRLCK, Start: 3 - t.role(), Len: 1}
	err := unix.FcntlFlock(t.file.Fd(), unix.F_OFD_GETLK, &l)
	return l.Type != unix.F_UNLCK, err
}

func (t *deviceTable) lock() error {
	t.mu.Lock()
	deadline := time.Now().Add(time.Second)
	for {
		err := t.setLock(0, unix.F_WRLCK)
		if err == nil {
			return nil
		}
		if err != unix.EAGAIN || time.Now().After(deadline) {
			t.mu.Unlock()
			return err
		}
		time.Sleep(time.Millisecond)
	}
}

func (t *deviceTable) unlock() {
	_ = t.setLock(0, unix.F_UNLCK)
	t.mu.Unlock()
}

const (
	maxDeviceSlots = 1000 // 面板订阅设备上限
	deviceSlotSize = 48   // 长度加设备键，足够容纳完整 IPv6 前缀
)

type deviceRow struct {
	table  *deviceTable
	offset int64
	limit  int
}

func (r *deviceRow) start(owner bool) int64 {
	if owner {
		return r.offset
	}
	return r.offset + int64(r.limit*deviceSlotSize)
}

func (r *deviceRow) claim(local map[string]int, key string) bool {
	t := r.table
	if key == "" || len(local) >= r.limit || t.lock() != nil {
		return false
	}
	defer t.unlock()
	alive, err := t.peerAlive()
	if err != nil {
		return false
	}
	if alive {
		peer := make([]byte, r.limit*deviceSlotSize)
		if _, err := t.file.ReadAt(peer, r.start(!t.owner)); err != nil {
			return false
		}
		count := len(local) + 1
		for len(peer) > 0 {
			n := int(peer[0])
			if n == 0 {
				break
			}
			if n >= deviceSlotSize {
				return false
			}
			other := string(peer[1 : 1+n])
			if other != key && local[other] == 0 {
				count++
			}
			peer = peer[deviceSlotSize:]
		}
		if count > r.limit {
			return false
		}
	}
	return r.publish(local, key) == nil
}

func (r *deviceRow) release(local map[string]int) {
	if r.table.lock() != nil {
		return
	}
	defer r.table.unlock()
	// 失败只会多占名额，下次成功写入整份本地集合时修正。
	_ = r.publish(local, "")
}

func (r *deviceRow) publish(local map[string]int, extra string) error {
	buf := make([]byte, r.limit*deviceSlotSize)
	rest := buf
	put := func(key string) bool {
		if len(rest) == 0 || len(key) == 0 || len(key) >= deviceSlotSize {
			return false
		}
		rest[0] = byte(len(key))
		copy(rest[1:], key)
		rest = rest[deviceSlotSize:]
		return true
	}
	for key := range local {
		if !put(key) {
			return errors.New("设备键不支持交接")
		}
	}
	if extra != "" && !put(extra) {
		return errors.New("设备键不支持交接")
	}
	// 先标记不可读，最后提交首字节。跨页短写时对方拒绝新设备，
	// 不会把新旧两份集合的拼接误当成完整集合而少算设备。
	f, off := r.table.file, r.start(r.table.owner)
	first := buf[0]
	buf[0] = 0xff
	if _, err := f.WriteAt(buf, off); err != nil {
		return err
	}
	_, err := f.WriteAt([]byte{first}, off)
	return err
}
