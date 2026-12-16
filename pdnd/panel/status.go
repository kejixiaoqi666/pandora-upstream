package panel

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// 本机资源采样：心跳的 HostMetrics 与 Hello 的 HostInfo 都从这里取（heartbeat_metrics.go）。
// 刻意只采粗粒度的机器指标，不含任何用户或地址信息。

// ResourcePair 是「已用 / 总量」，单位字节。
type ResourcePair struct {
	Used  uint64 `json:"used"`
	Total uint64 `json:"total"`
}

// RuntimeStatus 是一次资源采样。
type RuntimeStatus struct {
	CPU  float64      `json:"cpu"` // 百分比，0–100
	Mem  ResourcePair `json:"mem"`
	Swap ResourcePair `json:"swap"`
	Disk ResourcePair `json:"disk"`
}

// collectRuntimeStatus 采集本机的资源占用，另返回 CPU 是否可用。
//
// 只读 /proc 和 statfs，不依赖任何外部命令——节点端跑在各种精简镜像里，
// 指望 top / df 存在是不安全的。取不到的值留零：面板那边对零值的处理是
// 「显示为 0」，比整条上报失败强，至少心跳还在。
func (prev *cpuTicks) collectRuntimeStatus(read func() cpuTicks) (RuntimeStatus, bool) {
	var s RuntimeStatus
	cpu, ok := prev.percent(read)
	s.CPU = cpu
	s.Mem.Total, s.Mem.Used = memoryBytes()
	s.Swap.Total, s.Swap.Used = swapBytes()
	s.Disk.Total, s.Disk.Used = diskBytes("/")
	return s, ok
}

// meminfo 读 /proc/meminfo 里的若干项，单位统一成字节。
func meminfo(keys ...string) map[string]uint64 {
	out := make(map[string]uint64, len(keys))
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return out
	}
	want := make(map[string]bool, len(keys))
	for _, k := range keys {
		want[k] = true
	}
	for _, line := range strings.Split(string(data), "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok || !want[name] {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		n, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			continue
		}
		// /proc/meminfo 的单位是 kB
		out[name] = n * 1024
	}
	return out
}

func memoryBytes() (total, used uint64) {
	m := meminfo("MemTotal", "MemAvailable")
	total = m["MemTotal"]
	// 用 MemAvailable 而不是 MemFree：后者把页缓存算成「已用」，
	// 于是任何跑了一阵子的机器看上去内存都快满了。
	if avail := m["MemAvailable"]; avail <= total {
		used = total - avail
	}
	return total, used
}

func swapBytes() (total, used uint64) {
	m := meminfo("SwapTotal", "SwapFree")
	total = m["SwapTotal"]
	if free := m["SwapFree"]; free <= total {
		used = total - free
	}
	return total, used
}

type cpuTicks struct{ idle, total uint64 }

// 首拍短采样，之后用相邻有效读数求差。读失败保留基线，计数回退则重新起算。
func (prev *cpuTicks) percent(read func() cpuTicks) (float64, bool) {
	if prev.total == 0 {
		*prev = read()
		if prev.total == 0 {
			return 0, false
		}
		time.Sleep(100 * time.Millisecond)
	}
	cur := read()
	if cur.total == 0 {
		return 0, false
	}
	old := *prev
	*prev = cur
	if cur.total <= old.total || cur.idle < old.idle {
		return 0, false
	}
	total, idle := cur.total-old.total, cur.idle-old.idle
	if idle > total {
		return 0, false
	}
	return float64(total-idle) * 100 / float64(total), true
}

// cpuTimes 读 /proc/stat 第一行的累计时间片。
func cpuTimes() cpuTicks {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return cpuTicks{}
	}
	line, _, _ := strings.Cut(string(data), "\n")
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return cpuTicks{}
	}
	var idle, total uint64
	for i, f := range fields[1:] {
		n, err := strconv.ParseUint(f, 10, 64)
		if err != nil {
			return cpuTicks{}
		}
		total += n
		// 第 4 项是 idle，第 5 项是 iowait——等 IO 的时间不算在忙里，
		// 否则一台在拷贝大文件的机器会显示成 CPU 跑满。
		if i == 3 || i == 4 {
			idle += n
		}
	}
	return cpuTicks{idle, total}
}
