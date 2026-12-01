package kernel

import (
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

// 在线设备跟踪器的语义：同 IP 多连接按引用计数，设备上限按不同 IP 数判。
func TestOnlineDevicesRefCount(t *testing.T) {
	type step struct {
		leave bool
		ip    string
		want  bool // 只对 enter 有意义：是否放行
	}
	enter := func(ip string, want bool) step { return step{ip: ip, want: want} }
	leave := func(ip string) step { return step{leave: true, ip: ip} }
	const a, b, c = "203.0.113.1", "203.0.113.2", "203.0.113.3"
	// 2001:db8::/32 是文档保留段；v6a、v6b 同在一个 /64，v6c 在另一个。
	const v6a, v6b, v6c = "2001:db8:1:2::10", "2001:db8:1:2:a:b:c:d", "2001:db8:1:3::10"
	const v6net1, v6net2 = "2001:db8:1:2::/64", "2001:db8:1:3::/64"
	cases := []struct {
		name  string
		limit int
		steps []step
		want  []string // 最后上报的在线 IP；nil 表示用户不在上报里
	}{
		{"同 IP 两条连接关一条仍在线", 0, []step{enter(a, true), enter(a, true), leave(a)}, []string{a}},
		{"关掉全部才离线", 0, []step{enter(a, true), enter(a, true), leave(a), leave(a)}, nil},
		{"同 IP 多连接不额外占名额", 1, []step{enter(a, true), enter(a, true), enter(a, true), enter(b, false)}, []string{a}},
		{"上限按不同 IP 数", 2, []step{enter(a, true), enter(b, true), enter(c, false), enter(b, true)}, []string{a, b}},
		{"同 IP 只关一条不腾名额", 1, []step{enter(a, true), enter(a, true), leave(a), enter(b, false)}, []string{a}},
		{"IP 全部断开才腾名额", 1, []step{enter(a, true), enter(a, true), leave(a), leave(a), enter(b, true)}, []string{b}},
		{"被拒的连接不登记", 1, []step{enter(a, true), enter(b, false), leave(a)}, nil},
		{"多余的 leave 不让计数变负", 0, []step{enter(a, true), leave(a), leave(a), enter(a, true), enter(a, true), leave(a)}, []string{a}},
		{"不限设备", 0, []step{enter(a, true), enter(b, true), enter(c, true)}, []string{a, b, c}},
		{"同一 /64 下两个地址只占 1 个名额", 1, []step{enter(v6a, true), enter(v6b, true)}, []string{v6net1}},
		{"不同 /64 占 2 个名额", 2, []step{enter(v6a, true), enter(v6c, true), enter(v6b, true), enter(a, false)}, []string{v6net1, v6net2}},
		{"同 /64 关掉其中一个地址的连接仍在线", 0, []step{enter(v6a, true), enter(v6b, true), leave(v6a)}, []string{v6net1}},
		{"同 /64 的连接全关才离线", 0, []step{enter(v6a, true), enter(v6b, true), leave(v6a), leave(v6b)}, nil},
		{"IPv6 zone 不影响设备键", 1, []step{enter("fe80::1%eth0", true), enter("fe80::2", true)}, []string{"fe80::/64"}},
		{"IPv4 映射地址与 IPv4 同一设备", 1, []step{enter("::ffff:"+a, true), enter(a, true), leave("::ffff:" + a)}, []string{a}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var d onlineDevices
			user := core.User{ID: 42, DeviceLimit: tc.limit}
			for i, s := range tc.steps {
				if s.leave {
					d.leave(user, s.ip)
					continue
				}
				if got := d.enter(user, s.ip); got != s.want {
					t.Fatalf("第 %d 步 enter(%s)=%v，期望 %v", i, s.ip, got, s.want)
				}
			}
			got := d.snapshot()[user.ID]
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("在线 IP=%v，期望 %v", got, tc.want)
			}
			if tc.want == nil && len(d.byUser) != 0 {
				t.Fatalf("全部离线后仍留着 %d 个用户的记录", len(d.byUser))
			}
		})
	}
}

// 不同用户互不占名额；并发进出后不留任何记录（-race 下跑）。
func TestOnlineDevicesConcurrentNoLeak(t *testing.T) {
	var d onlineDevices
	const users, ips, rounds = 8, 4, 200
	var wg sync.WaitGroup
	for u := 0; u < users; u++ {
		for i := 0; i < ips; i++ {
			for k := 0; k < 3; k++ {
				wg.Add(1)
				go func(u, i int) {
					defer wg.Done()
					user := core.User{ID: int64(u), DeviceLimit: ips}
					ip := fmt.Sprintf("198.51.100.%d", i)
					for r := 0; r < rounds; r++ {
						if !d.enter(user, ip) {
							t.Errorf("用户 %d 的第 %d 个 IP 被拒：上限 %d 不该被同用户的其他 IP 占满", u, i, ips)
							return
						}
						_ = d.snapshot()
						d.leave(user, ip)
					}
				}(u, i)
			}
		}
	}
	wg.Wait()
	if got := d.snapshot(); len(got) != 0 || len(d.byUser) != 0 {
		t.Fatalf("全部离开后仍有在线记录：%v", got)
	}
}

// UoT 的空闲回收先看空闲、再调 releaseIdle；两步之间来了上行时 releaseIdle 在锁里复查失败，不让出正在用的设备，
// 设备数满时也不会被别的地址趁机占走。真实时序里这个窗口造不稳，这里按交错的结果直接走一遍。
func TestStreamDeviceReleaseIdleRechecks(t *testing.T) {
	var online onlineDevices
	user := core.User{ID: 43, DeviceLimit: 1}
	const mine, other = "203.0.113.1", "203.0.113.2"
	if !online.enter(user, mine) {
		t.Fatal("第一个设备应放行")
	}
	d := newStreamDevice(&online, user, mine)
	d.releaseIdle(func() bool { return false }) // 复查时已有上行
	if online.enter(user, other) {
		t.Fatal("复查失败时让出了设备：别的地址占走了名额")
	}
	d.releaseIdle(func() bool { return true }) // 真空闲
	if !online.enter(user, other) {
		t.Fatal("空闲时应让出设备")
	}
	if d.hold() {
		t.Fatal("名额已被别的地址占走，重新占应失败")
	}
	online.leave(user, other)
	if !d.hold() {
		t.Fatal("名额空出后应能重新占上")
	}
	d.release()
	if got := online.snapshot(); len(got) != 0 {
		t.Fatalf("释放后仍有在线记录：%v", got)
	}
}
