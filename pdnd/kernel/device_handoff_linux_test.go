package kernel

import (
	"os"
	"os/exec"
	"testing"

	"github.com/aegispanel/nodeagent/core"
	"golang.org/x/sys/unix"
)

const deviceTag = "00000001/in"

func deviceFile(t *testing.T) *os.File {
	t.Helper()
	fd, err := unix.MemfdCreate("devices", unix.MFD_ALLOW_SEALING|unix.MFD_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), "devices")
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func deviceCore() (*NativeCore, *onlineDevices) {
	c := NewNativeCore(nil)
	a := &vlessAdapter{}
	c.inbounds[deviceTag] = &nativeInbound{adapter: a}
	return c, &a.online
}

func bindTestDevices(t *testing.T, c *NativeCore, f *os.File, limits map[string]map[int64]int, owner bool) func() {
	t.Helper()
	undo, err := c.BindDevices(f, limits, owner)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(undo)
	return undo
}

func TestDeviceHandoff(t *testing.T) {
	old, a := deviceCore()
	next, b := deviceCore()
	other := "00000002/in"
	for _, c := range []*NativeCore{old, next} {
		c.inbounds[other] = &nativeInbound{adapter: &shadowTLSAdapter{inner: &shadowsocksAdapter{}}}
	}
	limits := map[string]map[int64]int{deviceTag: {7: 1}, other: {7: 1}}
	u := core.User{ID: 7, DeviceLimit: 1}
	x, y := "192.0.2.1", "2001:db8::1"
	if !a.enter(u, x) || !a.enter(u, "::ffff:"+x) {
		t.Fatal("准备旧代连接失败")
	}
	f := deviceFile(t)
	stop := bindTestDevices(t, old, f, limits, true)
	if f.Truncate(0) == nil {
		t.Fatal("未封大小")
	}
	detach := bindTestDevices(t, next, f, limits, false)
	if b.enter(u, y) || !b.enter(u, x) || !next.inbounds[other].adapter.(*shadowTLSAdapter).inner.online.enter(u, y) {
		t.Fatal("跨代去重或入站隔离失败")
	}
	b.leave(u, x)
	a.leave(u, x)
	if b.enter(u, y) {
		t.Fatal("旧代还有一条连接")
	}
	a.leave(u, x)
	if !b.enter(u, y) || a.enter(u, x) || !a.enter(u, "2001:db8::2") {
		t.Fatal("反向限制或 /64 去重失败")
	}
	stop()
	detach()
	detach()
	if b.enter(u, x) {
		t.Fatal("解绑丢失本地占用")
	}
	b.leave(u, y)
	if !b.enter(u, x) {
		t.Fatal("解绑后本地名额不回收")
	}
}

func TestDeviceHandoffRace(t *testing.T) {
	old, a := deviceCore()
	next, b := deviceCore()
	f := deviceFile(t)
	limits := map[string]map[int64]int{deviceTag: {7: 1}}
	bindTestDevices(t, old, f, limits, true)
	bindTestDevices(t, next, f, limits, false)
	u := core.User{ID: 7, DeviceLimit: 1}
	for range 100 {
		ch := make(chan bool, 2)
		go func() { ch <- a.enter(u, "192.0.2.1") }()
		go func() { ch <- b.enter(u, "192.0.2.2") }()
		first, second := <-ch, <-ch
		if first == second {
			t.Fatal("两代竞争应恰好放行一台")
		}
		a.leave(u, "192.0.2.1")
		b.leave(u, "192.0.2.2")
	}
}

func TestDeviceHandoffReject(t *testing.T) {
	old, _ := deviceCore()
	next, b := deviceCore()
	f := deviceFile(t)
	limits := map[string]map[int64]int{deviceTag: {7: 1}}
	bindTestDevices(t, old, f, limits, true)
	for _, bad := range []map[string]map[int64]int{{deviceTag: {8: 1}}, {deviceTag: {7: 0}}, {deviceTag: {7: 2}}, {"unknown": {7: 1}}} {
		if _, err := next.BindDevices(f, bad, false); err == nil {
			t.Fatal("名单不匹配仍成功")
		}
	}
	u := core.User{ID: 7, DeviceLimit: 1}
	b.enter(u, "192.0.2.1")
	if _, err := next.BindDevices(f, limits, false); err == nil {
		t.Fatal("新代有占用仍成功")
	}
	b.leave(u, "192.0.2.1")
	bindTestDevices(t, next, f, limits, false)
	c, _ := deviceCore()
	if _, err := c.BindDevices(f, limits, false); err == nil {
		t.Fatal("允许第三代绑定")
	}
	c.inbounds[deviceTag].adapter = &mieruAdapter{}
	if _, err := c.BindDevices(deviceFile(t), limits, true); err == nil {
		t.Fatal("允许不支持的适配器")
	}
}

func TestDeviceHandoffCrash(t *testing.T) {
	c, d := deviceCore()
	limits := map[string]map[int64]int{deviceTag: {7: 1}}
	u := core.User{ID: 7, DeviceLimit: 1}
	if os.Getenv("PDND_DEVICE_CHILD") == "1" {
		bindTestDevices(t, c, os.NewFile(3, "devices"), limits, false)
		if d.enter(u, "192.0.2.2") || !d.enter(u, "192.0.2.1") {
			t.Fatal("子进程未共享名额")
		}
		if err := d.shared[7].(*deviceRow).table.lock(); err != nil {
			t.Fatal(err)
		}
		os.Exit(23) // 持锁退出，不执行解绑
	}
	f := deviceFile(t)
	d.enter(u, "192.0.2.1")
	bindTestDevices(t, c, f, limits, true)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDeviceHandoffCrash$")
	cmd.ExtraFiles = []*os.File{f}
	cmd.Env = append(os.Environ(), "PDND_DEVICE_CHILD=1")
	if out, err := cmd.CombinedOutput(); err == nil || cmd.ProcessState.ExitCode() != 23 {
		t.Fatalf("子进程: %v %s", err, out)
	}
	d.leave(u, "192.0.2.1")
	if !d.enter(u, "192.0.2.2") {
		t.Fatal("子进程退出后仍持锁或占用名额")
	}
}
