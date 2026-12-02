package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// 其余系统状态用例不该依赖跑测试这台机器的盘有多满：默认读不到磁盘，磁盘项为 unknown。
func init() {
	statfs = func(string, *unix.Statfs_t) error { return errors.New("test: no disk") }
}

func statfsWithUsed(percent int) func(string, *unix.Statfs_t) error {
	return func(_ string, st *unix.Statfs_t) error {
		st.Blocks = 100
		st.Bsize = 4096
		st.Bavail = uint64(100 - percent)
		return nil
	}
}

func TestDiskComponentThresholds(t *testing.T) {
	old := statfs
	defer func() { statfs = old }()
	s := &Service{}
	cases := []struct {
		used  int
		state string
	}{{30, StateOK}, {79, StateOK}, {80, StateWarn}, {89, StateWarn}, {90, StateDown}, {99, StateDown}}
	for _, c := range cases {
		statfs = statfsWithUsed(c.used)
		got := s.diskComponent()
		if got.State != c.state || got.Metrics["used_percent"] != c.used {
			t.Fatalf("用量 %d%%：%+v，要 %s", c.used, got, c.state)
		}
	}
	statfs = func(string, *unix.Statfs_t) error { return errors.New("x") }
	if got := s.diskComponent(); got.State != StateUnknown {
		t.Fatalf("读不到应为 unknown：%+v", got)
	}
}

func TestHostsOf(t *testing.T) {
	got := hostsOf([]string{"https://b.example.test/", "a.example.test", "https://a.example.test:8443/x", " ", "", "https://b.example.test"})
	if len(got) != 2 || got[0] != "a.example.test" || got[1] != "b.example.test" {
		t.Fatalf("去重排序后应只剩两个主机：%v", got)
	}
	many := make([]string, 0, 30)
	for i := 0; i < 30; i++ {
		many = append(many, "https://h"+string(rune('a'+i%26))+string(rune('a'+i/26))+".example.test")
	}
	if n := len(hostsOf(many)); n != certMaxDomains {
		t.Fatalf("应截到 %d 个，得到 %d", certMaxDomains, n)
	}
}

func TestCertComponentWithoutDomains(t *testing.T) {
	s := &Service{}
	if got := s.certComponent(context.Background(), time.Now()); got.State != StateUnknown {
		t.Fatalf("没有域名清单应为 unknown：%+v", got)
	}
}
