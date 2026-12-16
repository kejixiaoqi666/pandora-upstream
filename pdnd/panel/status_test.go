package panel

import (
	"encoding/json"
	"runtime"
	"testing"
)

func TestHeartbeatCPUWindow(t *testing.T) {
	// 单核每秒 100 片。甲的 30 秒里只有最后 10 片全忙，乙只看到这 10 片。
	ticks := []cpuTicks{{800, 1000}, {805, 1010}, {3790, 3990}, {3795, 4000}, {}, {3795, 4010}, {3795, 4010}}
	read := func() cpuTicks {
		v := ticks[0]
		ticks = ticks[1:]
		return v
	}
	a, b := newHostMetrics(read), newHostMetrics(read)
	if a().CpuBp != 5000 || b().CpuBp != 5000 {
		t.Fatal("各自首拍应短采样")
	}
	if !a().Partial {
		t.Fatal("读失败不能当作空闲放行自动升级")
	}
	if got := a().CpuBp; got != 33 {
		t.Fatalf("甲 CPU = %d，期望 33", got)
	}
	if got := b().CpuBp; got != 10000 {
		t.Fatalf("乙 CPU = %d，期望 10000", got)
	}
	ticks = []cpuTicks{{3795, 4010}, {100, 200}, {105, 210}}
	if !a().Partial {
		t.Fatal("没有新增时间片时不能放行自动升级")
	}
	if !a().Partial {
		t.Fatal("计数回退时不能放行自动升级")
	}
	if got := a().CpuBp; got != 5000 {
		t.Fatalf("计数回退后应重新起算，CPU = %d", got)
	}
}

// 采集出来的值必须自洽：已用不超过总量，CPU 在 0–100 之间。
func TestCollectRuntimeStatusIsSelfConsistent(t *testing.T) {
	var prev cpuTicks
	s, _ := prev.collectRuntimeStatus(cpuTimes)

	if s.CPU < 0 || s.CPU > 100 {
		t.Errorf("CPU = %v，面板只接受 0–100", s.CPU)
	}
	for name, p := range map[string]ResourcePair{
		"mem": s.Mem, "swap": s.Swap, "disk": s.Disk,
	} {
		if p.Used > p.Total {
			t.Errorf("%s 已用 %d 超过总量 %d，面板会判成非法", name, p.Used, p.Total)
		}
	}

	// Linux 上至少内存要读得出来——读不到说明 /proc/meminfo 的解析坏了
	if runtime.GOOS == "linux" && s.Mem.Total == 0 {
		t.Error("Linux 上没采到内存总量")
	}
}

// 采样结构的 JSON 字段名（日志与排障时打印）保持稳定。
func TestRuntimeStatusJSONMatchesPanelContract(t *testing.T) {
	raw, err := json.Marshal(RuntimeStatus{
		CPU:  12.5,
		Mem:  ResourcePair{Used: 100, Total: 200},
		Swap: ResourcePair{Used: 1, Total: 2},
		Disk: ResourcePair{Used: 3, Total: 4},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"cpu", "mem", "swap", "disk"} {
		if _, ok := got[key]; !ok {
			t.Errorf("缺字段 %q", key)
		}
	}
	pair, ok := got["mem"].(map[string]any)
	if !ok {
		t.Fatal("mem 不是对象")
	}
	for _, key := range []string{"used", "total"} {
		if _, ok := pair[key]; !ok {
			t.Errorf("mem 缺字段 %q", key)
		}
	}
}

// 内存已用要按 MemAvailable 算，不能用 MemFree。
//
// MemFree 把页缓存算成「已用」，于是任何跑了一阵子的机器看上去内存都
// 快满了——运维会以为要加内存，实际那些缓存随时可以回收。
func TestMemoryUsesAvailableNotFree(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("只在 Linux 上有 /proc/meminfo")
	}
	total, used := memoryBytes()
	if total == 0 {
		t.Skip("读不到 /proc/meminfo")
	}
	m := meminfo("MemFree", "MemAvailable")
	// MemAvailable 通常明显大于 MemFree（差的就是可回收的缓存）。
	// 如果 used 是按 MemFree 算的，它会等于 total-MemFree。
	if free := m["MemFree"]; free > 0 && m["MemAvailable"] > free {
		if used == total-free {
			t.Error("内存已用是按 MemFree 算的，应当用 MemAvailable")
		}
	}
}
