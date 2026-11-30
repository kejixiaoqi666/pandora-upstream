package nettune

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// fakeHost 在临时目录里造一份 /proc、/sys 的最小树。
func fakeHost(t *testing.T, cc string, memKB int) string {
	t.Helper()
	root := t.TempDir()
	put := func(rel, v string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(v+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s := "proc/sys/net/"
	put(s+"ipv4/tcp_congestion_control", cc)
	put(s+"ipv4/tcp_available_congestion_control", "reno cubic bbr")
	put(s+"core/default_qdisc", "pfifo_fast")
	put(s+"core/rmem_max", "212992")
	put(s+"core/wmem_max", "212992")
	put(s+"core/rmem_default", "212992")
	put(s+"core/wmem_default", "212992")
	put(s+"core/somaxconn", "4096")
	put(s+"core/netdev_max_backlog", "1000")
	put(s+"ipv4/tcp_rmem", "4096 131072 6291456")
	put(s+"ipv4/tcp_wmem", "4096 16384 4194304")
	put(s+"ipv4/tcp_fastopen", "1")
	put(s+"ipv4/tcp_mtu_probing", "0")
	for _, k := range []string{"tcp_max_syn_backlog", "tcp_tw_reuse", "tcp_fin_timeout", "tcp_keepalive_time", "tcp_keepalive_intvl", "tcp_keepalive_probes", "tcp_slow_start_after_idle"} {
		put(s+"ipv4/"+k, "1")
	}
	put("proc/meminfo", "MemTotal:       "+strconv.Itoa(memKB)+" kB")
	put("proc/net/route", "Iface\tDestination\tGateway\nens5\t00000000\t0100A8C0\n")
	put("sys/class/net/ens5/mtu", "9001")
	return root
}

func TestReadSnapshot(t *testing.T) {
	root := fakeHost(t, "cubic", 8*1024*1024)
	s := Read(root)
	if s.CC != "cubic" || s.RmemMax != 212992 || s.MemMB != 8192 || s.DefaultIface != "ens5" || s.DefaultIfaceMTU != 9001 {
		t.Fatalf("快照不对：%+v", s)
	}
	if s.Partial {
		t.Fatalf("字段都在，不该是 partial：%+v", s)
	}
}

func TestReadMissingIsPartial(t *testing.T) {
	s := Read(t.TempDir())
	if !s.Partial {
		t.Fatal("空目录应是 partial")
	}
	if p := BuildPlan(s, false); !p.Skip {
		t.Fatal("读不到参数不该出调优方案")
	}
}

func TestPlanSkipsWhenBBROn(t *testing.T) {
	s := Read(fakeHost(t, "bbr", 8*1024*1024))
	if p := BuildPlan(s, false); !p.Skip || len(p.Settings) != 0 {
		t.Fatalf("已开 BBR 应跳过：%+v", p)
	}
	if p := BuildPlan(s, true); p.Skip || len(p.Settings) == 0 {
		t.Fatal("force 应强制出方案")
	}
}

func TestPlanSkipsWithoutBBRModule(t *testing.T) {
	s := Read(fakeHost(t, "cubic", 8*1024*1024))
	s.AvailableCC = "reno cubic"
	if p := BuildPlan(s, false); !p.Skip {
		t.Fatal("内核没有 bbr 应跳过")
	}
}

func planValue(p Plan, key string) string {
	for _, st := range p.Settings {
		if st.Key == key {
			return st.Value
		}
	}
	return ""
}

func TestPlanBufferByMemory(t *testing.T) {
	cases := map[int]string{8192: "4096 131072 67108864", 2048: "4096 131072 16777216", 512: "4096 131072 6291456"}
	for memMB, want := range cases {
		s := Read(fakeHost(t, "cubic", memMB*1024))
		// 512MB 档的上限 4MB 小于机器现有的 6MB，只调大不调小，保持原值
		if got := planValue(BuildPlan(s, false), "net.ipv4.tcp_rmem"); got != want {
			t.Fatalf("%dMB tcp_rmem=%q 期望 %q", memMB, got, want)
		}
	}
}

func TestPlanOnlyNetworkKeys(t *testing.T) {
	for _, st := range BuildPlan(Read(fakeHost(t, "cubic", 8*1024*1024)), false).Settings {
		if !strings.HasPrefix(st.Key, "net.") {
			t.Fatalf("方案只能含网络键，出现 %s", st.Key)
		}
	}
}

// 只调大不调小：机器上已有更大的值原样保留；队列只替换老式 FIFO，已经是 fq 的不写。
func TestPlanOnlyRaises(t *testing.T) {
	root := fakeHost(t, "reno", 8*1024*1024)
	for k, v := range map[string]string{
		"proc/sys/net/core/somaxconn":       "131072",
		"proc/sys/net/core/wmem_max":        "134217728",
		"proc/sys/net/core/default_qdisc":   "fq",
		"proc/sys/net/ipv4/tcp_mtu_probing": "2",
	} {
		if err := os.WriteFile(filepath.Join(root, k), []byte(v+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := BuildPlan(Read(root), false)
	if got := planValue(p, "net.core.somaxconn"); got != "131072" {
		t.Fatalf("somaxconn 不该调小：%q", got)
	}
	if got := planValue(p, "net.core.wmem_max"); got != "134217728" {
		t.Fatalf("wmem_max 不该调小：%q", got)
	}
	if got := planValue(p, "net.core.default_qdisc"); got != "" {
		t.Fatalf("已是 fq 不该再写：%q", got)
	}
	if got := planValue(p, "net.ipv4.tcp_mtu_probing"); got != "" {
		t.Fatalf("mtu_probing 已不小于 1 不该改：%q", got)
	}
}

func TestPlanSkipsOtherCongestionControl(t *testing.T) {
	for _, cc := range []string{"bbr2", "hybla", "westwood"} {
		if p := BuildPlan(Read(fakeHost(t, cc, 8*1024*1024)), false); !p.Skip {
			t.Fatalf("%s 是别人配的拥塞控制，不该动", cc)
		}
	}
}

func TestApplyThenRestore(t *testing.T) {
	root := fakeHost(t, "cubic", 8*1024*1024)
	plan := BuildPlan(Read(root), false)
	res, err := Apply(root, plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied) != len(plan.Settings) || len(res.Skipped) != 0 {
		t.Fatalf("应用结果不对：%+v", res)
	}
	after := Read(root)
	if after.CC != "bbr" || after.Qdisc != "fq" || after.RmemMax != 67108864 || after.MTUProbing != 1 {
		t.Fatalf("应用后参数不对：%+v", after)
	}
	conf, _ := os.ReadFile(filepath.Join(root, confFile))
	if !strings.Contains(string(conf), "net.ipv4.tcp_congestion_control = bbr") {
		t.Fatalf("sysctl 配置没写：%s", conf)
	}
	if _, err := os.Stat(filepath.Join(root, modulesFile)); err != nil {
		t.Fatal("bbr 模块自启文件没写")
	}
	// 再次应用（force）不覆盖第一次的备份
	if _, err := Apply(root, BuildPlan(Read(root), true)); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(root); err != nil {
		t.Fatal(err)
	}
	back := Read(root)
	if back.CC != "cubic" || back.Qdisc != "pfifo_fast" || back.RmemMax != 212992 || back.MTUProbing != 0 {
		t.Fatalf("还原后应回到最初：%+v", back)
	}
	for _, p := range []string{confFile, modulesFile, backupFile} {
		if _, err := os.Stat(filepath.Join(root, p)); err == nil {
			t.Fatalf("还原后 %s 应已删除", p)
		}
	}
}

func TestApplyUnsupportedKeySkipped(t *testing.T) {
	root := fakeHost(t, "cubic", 8*1024*1024)
	// net.ipv4.no_such_key 在本机内核里不存在（父目录没有这个文件），写入失败
	plan := Plan{Settings: []Setting{{"net.core.somaxconn", "8192"}, {"net.ipv4.no_such_dir.key", "1"}}}
	res, err := Apply(root, plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied) != 1 || len(res.Skipped) != 1 || res.Skipped[0] != "net.ipv4.no_such_dir.key" {
		t.Fatalf("应只跳过不存在的键：%+v", res)
	}
	conf, _ := os.ReadFile(filepath.Join(root, confFile))
	if strings.Contains(string(conf), "no_such_dir") {
		t.Fatal("没写成功的键不该进持久化配置")
	}
}

func TestRestoreWithoutBackup(t *testing.T) {
	if _, err := Restore(t.TempDir()); err == nil {
		t.Fatal("没备份应报错")
	}
}
