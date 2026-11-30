// Package nettune 检测本机网络内核参数，并在需要时应用一组只含网络的调优（BBR + fq、缓冲区、连接队列等）。
//
// 规则：拥塞控制还是发行版缺省的 cubic / reno（也就是还没有 bbr）才调；已经是 bbr（含别人配好的）、bbr2、hybla 等
// 别的一律不动（force 除外）。数值类参数只调大不调小；只写网络类键，不碰 vm.*、透明大页、句柄上限；
// 应用前保存旧值，可原样还原。所有读写都以 root 目录为前缀，生产传空串即 "/"，测试传临时目录。
package nettune

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// 方案会读到的键（Snapshot.Cur 里有它们的当前值，读不到的不在表里）。
var planKeys = []string{
	"net.core.default_qdisc", "net.ipv4.tcp_congestion_control",
	"net.core.rmem_max", "net.core.wmem_max", "net.ipv4.tcp_rmem", "net.ipv4.tcp_wmem",
	"net.core.somaxconn", "net.core.netdev_max_backlog", "net.ipv4.tcp_max_syn_backlog",
	"net.ipv4.tcp_fastopen", "net.ipv4.tcp_fin_timeout", "net.ipv4.tcp_keepalive_time",
	"net.ipv4.tcp_keepalive_intvl", "net.ipv4.tcp_keepalive_probes", "net.ipv4.tcp_mtu_probing",
	"net.ipv4.tcp_slow_start_after_idle",
}

// Snapshot 是一次检测的结果。读不到的项为零值，Partial 为真（非 Linux 或被裁掉 /proc 的容器）。
type Snapshot struct {
	CC              string // net.ipv4.tcp_congestion_control
	Qdisc           string // net.core.default_qdisc
	AvailableCC     string // net.ipv4.tcp_available_congestion_control
	RmemMax         int64
	MTUProbing      int
	MemMB           int
	DefaultIface    string
	DefaultIfaceMTU int
	Cur             map[string]string // planKeys 的当前值
	Partial         bool
}

// BBROn 说明当前已经在用 BBR。
func (s Snapshot) BBROn() bool { return s.CC == "bbr" }

func sysctlPath(root, key string) string {
	return filepath.Join(root, "/proc/sys", filepath.FromSlash(strings.ReplaceAll(key, ".", "/")))
}

func readTrim(path string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(b)), true
}

// Read 读本机当前的网络参数。
func Read(root string) Snapshot {
	s := Snapshot{Cur: make(map[string]string, len(planKeys))}
	for _, k := range planKeys {
		if v, ok := readTrim(sysctlPath(root, k)); ok {
			s.Cur[k] = strings.Join(strings.Fields(v), " ")
		} else {
			s.Partial = true
		}
	}
	s.CC = s.Cur["net.ipv4.tcp_congestion_control"]
	s.Qdisc = s.Cur["net.core.default_qdisc"]
	s.RmemMax, _ = strconv.ParseInt(s.Cur["net.core.rmem_max"], 10, 64)
	s.MTUProbing, _ = strconv.Atoi(s.Cur["net.ipv4.tcp_mtu_probing"])
	if v, ok := readTrim(sysctlPath(root, "net.ipv4.tcp_available_congestion_control")); ok {
		s.AvailableCC = v
	} else {
		s.Partial = true
	}
	s.MemMB = memTotalMB(root, &s.Partial)
	s.DefaultIface, s.DefaultIfaceMTU = defaultIface(root, &s.Partial)
	return s
}

func memTotalMB(root string, partial *bool) int {
	f, err := os.Open(filepath.Join(root, "/proc/meminfo"))
	if err != nil {
		*partial = true
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "MemTotal:"); ok {
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				if kb, err := strconv.ParseInt(fields[0], 10, 64); err == nil {
					return int(kb / 1024)
				}
			}
		}
	}
	*partial = true
	return 0
}

// defaultIface 从 /proc/net/route 找默认路由的网卡及其 MTU。
func defaultIface(root string, partial *bool) (string, int) {
	f, err := os.Open(filepath.Join(root, "/proc/net/route"))
	if err != nil {
		*partial = true
		return "", 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Scan() // 表头
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) > 1 && fields[1] == "00000000" {
			mtu, ok := readTrim(filepath.Join(root, "/sys/class/net", fields[0], "mtu"))
			n, _ := strconv.Atoi(mtu)
			if !ok {
				*partial = true
			}
			return fields[0], n
		}
	}
	return "", 0
}

// Setting 是一条要写的内核参数。
type Setting struct{ Key, Value string }

// Plan 是调优方案。Skip 为真时 Settings 为空，Reason 写明原因。
type Plan struct {
	Skip     bool
	Reason   string
	Settings []Setting
}

// BuildPlan 按本机现状出方案。只有拥塞控制是 cubic / reno 才调（force 除外）；内核没有 BBR 也不动。
func BuildPlan(s Snapshot, force bool) Plan {
	if s.CC == "" {
		return Plan{Skip: true, Reason: "读不到拥塞控制设置（非 Linux、容器或只读 /proc/sys）"}
	}
	if !force && s.CC != "cubic" && s.CC != "reno" {
		return Plan{Skip: true, Reason: "拥塞控制已是 " + s.CC + "，不去动"}
	}
	if !hasWord(s.AvailableCC, "bbr") {
		return Plan{Skip: true, Reason: "内核没有 BBR 可用，未改动"}
	}
	return Plan{Settings: build(s)}
}

func hasWord(list, w string) bool {
	for _, f := range strings.Fields(list) {
		if f == w {
			return true
		}
	}
	return false
}

// bufMax 是 TCP 缓冲上限（字节），按内存分档：小内存机器不放大。
func bufMax(memMB int) int64 {
	switch {
	case memMB >= 4096:
		return 64 << 20
	case memMB >= 1024:
		return 16 << 20
	default:
		return 4 << 20
	}
}

// raiseInt 数值只调大：当前值更大（或读不到）就用当前值。
func raiseInt(cur string, want int64) string {
	if n, err := strconv.ParseInt(cur, 10, 64); err == nil && n > want {
		return cur
	}
	return strconv.FormatInt(want, 10)
}

// raiseTriple 三段式「最小 缺省 最大」只把最大值放大到 want；读不到或格式不对返回空串（不写）。
func raiseTriple(cur string, want int64) string {
	f := strings.Fields(cur)
	if len(f) != 3 {
		return ""
	}
	if n, err := strconv.ParseInt(f[2], 10, 64); err != nil || n >= want {
		return cur
	}
	return f[0] + " " + f[1] + " " + strconv.FormatInt(want, 10)
}

// build 按现状生成各键的目标值：数值只调大不调小，队列只替换老式 FIFO / fq_codel，三段式只放大最大值。
func build(s Snapshot) []Setting {
	buf := bufMax(s.MemMB)
	somax, backlog, syn := int64(8192), int64(250000), int64(8192)
	if s.MemMB < 1024 {
		somax, backlog, syn = 1024, 1000, 1024
	}
	var out []Setting
	add := func(k, v string) {
		if v != "" {
			out = append(out, Setting{k, v})
		}
	}
	add("net.ipv4.tcp_congestion_control", "bbr")
	switch s.Qdisc {
	case "pfifo_fast", "pfifo", "bfifo", "fq_codel":
		add("net.core.default_qdisc", "fq")
	}
	add("net.core.rmem_max", raiseInt(s.Cur["net.core.rmem_max"], buf))
	add("net.core.wmem_max", raiseInt(s.Cur["net.core.wmem_max"], buf))
	add("net.ipv4.tcp_rmem", raiseTriple(s.Cur["net.ipv4.tcp_rmem"], buf))
	add("net.ipv4.tcp_wmem", raiseTriple(s.Cur["net.ipv4.tcp_wmem"], buf))
	add("net.core.somaxconn", raiseInt(s.Cur["net.core.somaxconn"], somax))
	add("net.core.netdev_max_backlog", raiseInt(s.Cur["net.core.netdev_max_backlog"], backlog))
	add("net.ipv4.tcp_max_syn_backlog", raiseInt(s.Cur["net.ipv4.tcp_max_syn_backlog"], syn))
	if _, ok := s.Cur["net.ipv4.tcp_slow_start_after_idle"]; ok {
		add("net.ipv4.tcp_slow_start_after_idle", "0")
	}
	if s.MTUProbing == 0 {
		add("net.ipv4.tcp_mtu_probing", "1")
	}
	if fo, err := strconv.Atoi(s.Cur["net.ipv4.tcp_fastopen"]); err == nil && fo < 3 {
		add("net.ipv4.tcp_fastopen", "3")
	}
	for _, kv := range [][2]string{
		{"net.ipv4.tcp_fin_timeout", "10"}, {"net.ipv4.tcp_keepalive_time", "300"},
		{"net.ipv4.tcp_keepalive_intvl", "30"}, {"net.ipv4.tcp_keepalive_probes", "5"},
	} {
		if _, ok := s.Cur[kv[0]]; ok {
			add(kv[0], kv[1])
		}
	}
	return out
}
