package kernel

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/meter"
)

func TestUserSessionsMeterGrowFailure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "meter")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s := userSessions{meter: meter.New(dir), nodeID: "node"}
	user := core.User{ID: 1}
	first := s.open(user, 0)
	if first == nil {
		t.Fatal("首个会话登记失败")
	}
	for id := int64(2); id <= 256; id++ {
		sess := s.open(core.User{ID: id}, 0)
		if sess == nil {
			t.Fatalf("第 %d 个键分配失败", id)
		}
		sess.close()
	}
	s.snapshot()
	// 已映射的文件仍可写，下一块无法创建（不依赖测试进程权限）。
	if err := os.Rename(dir, dir+"-away"); err != nil {
		t.Fatal(err)
	}
	next := core.User{ID: 257}
	if sess := s.open(next, 0); sess != nil {
		t.Error("第 257 个键分配失败仍放行新会话")
		sess.close()
	}
	if c := s.retain(next); c != nil {
		t.Error("分配失败仍放行子流")
		s.release(c)
	}
	if s.liveCount() != 1 || len(s.conns) != 1 || len(s.traffic) != 1 {
		t.Error("登记失败后留下会话或计数器")
	}
	first.up().Add(10)
	first.close()
	s.snapshot()
	first.addUp(3)
	s.add(user, 0, 5)
	c := s.retain(user)
	if c == nil {
		t.Fatal("已有键不能复用")
	}
	c.down.Add(2)
	s.release(c)
	if err := os.Rename(dir+"-away", dir); err != nil {
		t.Fatal(err)
	}
	retry := s.open(next, 0)
	if retry == nil || !retry.counter.mapped {
		t.Fatal("恢复后未重新分配持久计数")
	}
	retry.close()
	if got := s.snapshot(); len(got) != 0 {
		t.Fatalf("持久计数不应从内存上报：%v", got)
	}
	d, err := meter.Pending(dir, 10, meter.Mark{})
	if err != nil || len(d) != 1 || d[0].ID != user.ID || d[0].Up != 13 || d[0].Down != 7 {
		t.Fatalf("已有会话、迟到 UDP 与子流计数不符：%v, %v", d, err)
	}
}
