package fwhelper

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScanBounds(t *testing.T) {
	type field struct {
		name     string
		set      func(*Scan, int)
		min, max int
	}
	fields := []field{
		{"fast_rate", func(s *Scan, v int) { s.FastRate = v }, 1, 10000},
		{"fast_burst", func(s *Scan, v int) { s.FastBurst = v }, 1, 10000},
		{"slow_per_min", func(s *Scan, v int) { s.SlowPerMin = v }, 1, 100000},
		{"slow_burst", func(s *Scan, v int) { s.SlowBurst = v }, 1, 10000},
		{"ttl_sec", func(s *Scan, v int) { s.TTLSec = v }, 60, 86400},
	}
	for _, f := range fields {
		for _, c := range []struct {
			v  int
			ok bool
		}{{f.min - 1, false}, {f.min, true}, {f.min + 1, true}, {f.max - 1, true}, {f.max, true}, {f.max + 1, false}} {
			r := baseRules()
			f.set(&r.Scan, c.v)
			_, err := r.Compile(testNow)
			if (err == nil) != c.ok {
				t.Errorf("%s=%d：期望通过=%v，err=%v", f.name, c.v, c.ok, err)
			}
		}
	}
}

func TestServedPortsLimitBoundary(t *testing.T) {
	r := baseRules()
	r.ServedPorts = nil
	for i := 0; i < MaxServedPorts; i++ {
		r.ServedPorts = append(r.ServedPorts, 1+i)
	}
	if _, err := r.Compile(testNow); err != nil {
		t.Fatalf("刚好 %d 个端口应通过：%v", MaxServedPorts, err)
	}
	r.ServedPorts = append(r.ServedPorts, 5000)
	if _, err := r.Compile(testNow); err == nil {
		t.Fatal("多一个应拒绝")
	}
}

func TestNeverBlockLimitBoundary(t *testing.T) {
	r := baseRules()
	r.NeverBlock = nil
	for i := 0; i < MaxNeverBlock; i++ {
		r.NeverBlock = append(r.NeverBlock, fmt.Sprintf("10.%d.%d.0/24", i/256, i%256))
	}
	if _, err := r.Compile(testNow); err != nil {
		t.Fatalf("刚好 %d 条 never-block 应通过：%v", MaxNeverBlock, err)
	}
	r.NeverBlock = append(r.NeverBlock, "11.0.0.0/24")
	if _, err := r.Compile(testNow); err == nil {
		t.Fatal("多一条应拒绝")
	}
}

func TestDenyTTLLowerBound(t *testing.T) {
	r := baseRules()
	r.Deny[0].ExpiresUnix = exp(1)
	if _, err := r.Compile(testNow); err != nil {
		t.Fatalf("ttl_sec=1 应通过：%v", err)
	}
}

func paddedRules(t *testing.T, size int) []byte {
	t.Helper()
	good := mustJSON(t, baseRules())
	return append(good, []byte(strings.Repeat(" ", size-len(good)))...)
}

func TestParseSizeBoundary(t *testing.T) {
	if _, err := Parse(paddedRules(t, MaxFileBytes)); err != nil {
		t.Fatalf("刚好 %d 字节应通过：%v", MaxFileBytes, err)
	}
	if _, err := Parse(paddedRules(t, MaxFileBytes+1)); err == nil {
		t.Fatal("多 1 字节应拒绝")
	}
}

func TestRunReadSizeBoundary(t *testing.T) {
	e := newEnv(t)
	e.writeRules(t, paddedRules(t, MaxFileBytes))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := e.status(t); !st.OK || !st.Applied {
		t.Fatalf("刚好上限大小的文件应被应用：%+v", st)
	}
}

func TestDisjointDenyNestedEqualTTLNotSplit(t *testing.T) {
	out, err := disjointDeny([]DenyElem{
		{Prefix: netip.MustParsePrefix("198.51.100.0/24"), TTL: time.Minute},
		{Prefix: netip.MustParsePrefix("198.51.100.77/32"), TTL: time.Minute},
	})
	if err != nil || len(out) != 1 || out[0].Prefix.Bits() != 24 {
		t.Fatalf("被包含且有效期相同的不该把外层拆开：%v %v", out, err)
	}
}

func TestRenderChunkBoundary(t *testing.T) {
	// 字面量而不是常量：改了每行元素数，这里要跟着有意识地改
	for n, want := range map[int]int{500: 1, 501: 2, 1000: 2, 1001: 3} {
		c := compileBase(t, func(r *Rules) {
			r.Deny = nil
			for i := 0; i < n; i++ {
				r.Deny = append(r.Deny, Deny{Prefix: fmt.Sprintf("20.%d.%d.0/24", i/256, i%256), ExpiresUnix: exp(60)})
			}
		})
		if got := strings.Count(Render(c), "add element "+tbl+" deny4"); got != want {
			t.Errorf("%d 个元素应分 %d 行，得 %d", n, want, got)
		}
	}
}

func TestRenderFlushesEveryStaticSet(t *testing.T) {
	s := Render(compileBase(t, nil))
	for _, name := range []string{"served", "never4", "never6", "deny4", "deny6"} {
		if !strings.Contains(s, "flush set "+tbl+" "+name+"\n") {
			t.Errorf("静态集合 %s 应先清空再重填，否则撤掉的规则会留在内核里", name)
		}
	}
	for _, name := range []string{"fast4", "fast6", "slow4", "slow6", "scanners4", "scanners6"} {
		if strings.Contains(s, "flush set "+tbl+" "+name) {
			t.Errorf("检测集合 %s 不能清空：里面是已标记的来源", name)
		}
	}
}

func TestRunApplyFailureThenRetryReapplies(t *testing.T) {
	e := newEnv(t)
	e.r.exists = true
	e.r.applyErr = fmt.Errorf("暂时失败")
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.r.applyErr, e.r.applies = nil, nil
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.r.applies) != 1 {
		t.Fatal("上次失败后，同样的文件要重新应用，不能当作没变化")
	}
	if st := e.status(t); !st.OK || !st.Applied {
		t.Fatalf("状态：%+v", st)
	}
}

func TestRunBadFileDoesNotRollBackWhileTableExists(t *testing.T) {
	e := newEnv(t)
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.r.applies = nil
	e.writeRules(t, []byte(`{"version":1,"enabled":true,"served_ports":[0]}`))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.r.applies) != 0 {
		t.Fatal("表还在时，坏文件不该触发回退（内核里跑的就是上一份）")
	}
	if _, err := os.Stat(filepath.Join(e.h.StateDir, lastGoodName)); err != nil {
		t.Fatal("last-good 应还在")
	}
}

func TestRealNftCheckDoesNotApplyAndEmptyTableIsAbsent(t *testing.T) {
	inNetns(t, func(t *testing.T) {
		r := ExecRunner{Bin: FindNft()}
		ctx := context.Background()
		if exists, err := r.TableExists(ctx); err != nil || exists {
			t.Fatalf("空的命名空间里表不存在，且不是错误：%v %v", exists, err)
		}
		c := compileBase(t, nil)
		c.Served = []uint16{443}
		if err := r.Check(ctx, Render(c)); err != nil {
			t.Fatal(err)
		}
		if exists, _ := r.TableExists(ctx); exists {
			t.Fatal("Check 是干跑，不能改内核")
		}
		if err := r.Check(ctx, "add rule inet pandora_defense nope nope\n"); err == nil {
			t.Fatal("坏脚本的干跑应失败")
		}
		if err := r.Apply(ctx, Render(c)); err != nil {
			t.Fatal(err)
		}
		if exists, _ := r.TableExists(ctx); !exists {
			t.Fatal("Apply 之后表应存在")
		}
	})
}
