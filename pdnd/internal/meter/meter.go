// Package meter 把转发原子计数放在预分配的共享文件中。只有面板会话推进已确认水位，
// 旧代只管累加；进程被杀后无需从旧进程取快照。此处不承诺断电持久性。
package meter

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/unix"
)

type Key struct {
	Node  string
	ID    int64
	Group string
	Code  int
}
type Counts struct{ Up, Down atomic.Int64 }
type slot struct {
	Counts
	Ack    Counts
	Length atomic.Uint64
	Key    [216]byte
}

const chunk = 256 * int(unsafe.Sizeof(slot{}))

type Writer struct {
	mu    sync.Mutex
	dir   string
	files []*os.File
	free  []slot
	keys  map[Key]*Counts
}

func New(dir string) *Writer { return &Writer{dir: dir, keys: make(map[Key]*Counts)} }

func mapSlots(f *os.File) ([]byte, []slot, error) {
	data, err := unix.Mmap(int(f.Fd()), 0, chunk, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return nil, nil, err
	}
	return data, unsafe.Slice((*slot)(unsafe.Pointer(&data[0])), 256), nil
}

// 文件锁与写入进程同寿命。先实际分配磁盘块再发布，防止磁盘满时 mmap 写入 SIGBUS。
func (w *Writer) grow() error {
	f, err := os.CreateTemp(w.dir, ".alloc-*")
	if err != nil {
		return err
	}
	defer func() {
		if f != nil {
			_ = os.Remove(f.Name())
			_ = f.Close()
		}
	}()
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	if _, err = f.Write(make([]byte, chunk)); err != nil {
		return err
	}
	data, slots, err := mapSlots(f)
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(w.dir, "meter-"+filepath.Base(f.Name()))); err != nil {
		_ = unix.Munmap(data)
		return err
	}
	w.files = append(w.files, f)
	w.free = slots
	f = nil
	return nil
}

func (w *Writer) Counter(k Key) (*Counts, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if c := w.keys[k]; c != nil {
		return c, nil
	}
	b, err := json.Marshal(k)
	if err != nil {
		return nil, err
	}
	if len(b) > len(slot{}.Key) {
		return nil, errors.New("流量键过长")
	}
	if len(w.free) == 0 {
		if err = w.grow(); err != nil {
			return nil, err
		}
	}
	s := &w.free[0]
	w.free = w.free[1:]
	copy(s.Key[:], b)
	s.Length.Store(uint64(len(b)))
	w.keys[k] = &s.Counts
	return &s.Counts, nil
}

type Mark struct {
	File     string
	Index    int
	Up, Down int64
}
type Delta struct {
	Key
	Up, Down int64
	Mark     Mark
}

func visit(dir, name string, fn func([]slot, bool) error) error {
	if !strings.HasPrefix(name, "meter-.alloc-") || filepath.Base(name) != name {
		return errors.New("非法计数文件名")
	}
	path := filepath.Join(dir, name)
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() != int64(chunk) {
		return fmt.Errorf("计数文件长度异常: %s", name)
	}
	err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
	if err != nil && !errors.Is(err, unix.EWOULDBLOCK) {
		return err
	}
	dead := err == nil
	data, slots, err := mapSlots(f)
	if err != nil {
		return err
	}
	err = fn(slots, dead)
	return errors.Join(err, unix.Munmap(data))
}

// Pending 和 Confirm 仅由同一面板的主动上报循环串行调用。
func Pending(dir string, limit int, after Mark) ([]Delta, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []Delta
	for _, f := range files {
		name := f.Name()
		if name < after.File || !strings.HasPrefix(name, "meter-.alloc-") {
			continue
		}
		err = visit(dir, name, func(slots []slot, dead bool) error {
			empty := true
			for i := range slots {
				s := &slots[i]
				n := s.Length.Load()
				if n == 0 {
					continue
				}
				if n > uint64(len(s.Key)) {
					return errors.New("计数键损坏")
				}
				u, d := s.Up.Load(), s.Down.Load()
				du, dd := u-s.Ack.Up.Load(), d-s.Ack.Down.Load()
				if du == 0 && dd == 0 {
					continue
				}
				if du < 0 || dd < 0 {
					return errors.New("计数水位回退")
				}
				empty = false
				if name == after.File && i <= after.Index {
					continue
				}
				var k Key
				if err := json.Unmarshal(s.Key[:n], &k); err != nil {
					return err
				}
				out = append(out, Delta{k, du, dd, Mark{name, i, u, d}})
				if len(out) == limit {
					break
				}
			}
			if empty && dead {
				return os.Remove(filepath.Join(dir, name))
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

// ACK 后逐文件写入绝对水位。任一位置被杀都可用同一份报告重复执行。
func Confirm(dir string, marks []Mark) error {
	for len(marks) > 0 {
		name := marks[0].File
		err := visit(dir, name, func(slots []slot, _ bool) error {
			for len(marks) > 0 && marks[0].File == name {
				m := marks[0]
				if m.Index < 0 || m.Index >= len(slots) {
					return errors.New("非法计数位置")
				}
				s := &slots[m.Index]
				if m.Up < s.Ack.Up.Load() || m.Down < s.Ack.Down.Load() || m.Up > s.Up.Load() || m.Down > s.Down.Load() {
					return errors.New("非法确认水位")
				}
				s.Ack.Up.Store(m.Up)
				s.Ack.Down.Store(m.Down)
				marks = marks[1:]
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}
