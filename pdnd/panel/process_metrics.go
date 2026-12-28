package panel

import (
	"os"
	"strconv"
	"strings"
)

// 心跳里节点端进程自己的指标（HostMetrics.process_*）：只读 /proc/self，不起协程、不睡眠。

// procCPU 记着上一拍的本进程节拍与整机总节拍，两者都是 USER_HZ 单位，差值相除就是占整机的比例。
type procCPU struct{ proc, total uint64 }

// sample 读一次本进程与整机的节拍，换成相对上一拍的万分比；第一拍或计数回退时只起算、回 0。
func (p *procCPU) sample(proc, total uint64) uint32 {
	old := *p
	*p = procCPU{proc, total}
	if old.total == 0 || total <= old.total || proc < old.proc {
		return 0
	}
	return uint32(clampRound(float64(proc-old.proc)*10000/float64(total-old.total), 0, 10000))
}

// processTicks 是 /proc/self/stat 的 utime + stime。
func processTicks() (uint64, bool) {
	b, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return 0, false
	}
	return parseProcStatTicks(b)
}

// parseProcStatTicks 取 stat 的第 14、15 列（utime、stime）。第 2 列进程名带括号、可能含空格，从最后一个「)」之后数。
func parseProcStatTicks(b []byte) (uint64, bool) {
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, false
	}
	f := strings.Fields(s[i+1:]) // f[0] 是第 3 列 state
	if len(f) < 13 {
		return 0, false
	}
	u, err1 := strconv.ParseUint(f[11], 10, 64)
	st, err2 := strconv.ParseUint(f[12], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return u + st, true
}

// processRSS 是 /proc/self/statm 第 2 列（常驻页数）乘页大小；读不到回 0。
func processRSS() uint64 {
	b, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) < 2 {
		return 0
	}
	pages, err := strconv.ParseUint(f[1], 10, 64)
	if err != nil {
		return 0
	}
	return pages * uint64(os.Getpagesize())
}
