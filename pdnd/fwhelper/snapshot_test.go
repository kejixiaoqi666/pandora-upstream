package fwhelper

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const setJSON = `{"nftables":[{"metainfo":{"version":"1.0.9"}},{"set":{"family":"inet","name":"scanners4","table":"pandora_defense","type":"ipv4_addr","handle":1,"size":65536,"flags":["timeout","dynamic"],"timeout":600,"elem":[{"elem":{"val":"192.0.2.9","expires":590}},{"elem":{"val":"192.0.2.10","timeout":300,"expires":120}},"192.0.2.11"]}}]}`

func TestParseSnapshotSet(t *testing.T) {
	got, err := ParseSnapshotSet([]byte(setJSON))
	if err != nil {
		t.Fatal(err)
	}
	want := []FlaggedSource{
		{Addr: "192.0.2.9", ExpiresSec: 590, TimeoutSec: 600},  // 没写 timeout：用集合默认的
		{Addr: "192.0.2.10", ExpiresSec: 120, TimeoutSec: 300}, // 元素自己的 timeout
		{Addr: "192.0.2.11", ExpiresSec: 600, TimeoutSec: 600}, // 纯字符串元素
	}
	if len(got) != len(want) {
		t.Fatalf("得到 %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("第 %d 个：%+v，期望 %+v", i, got[i], want[i])
		}
	}
	// 空集合（没有 elem 字段）
	empty := `{"nftables":[{"set":{"name":"scanners4","timeout":600}}]}`
	if got, err := ParseSnapshotSet([]byte(empty)); err != nil || len(got) != 0 {
		t.Fatalf("空集合：%v %v", got, err)
	}
	// IPv6 地址规范化
	v6 := `{"nftables":[{"set":{"name":"scanners6","timeout":600,"elem":[{"elem":{"val":"2001:0db8:0:0::","expires":5}}]}}]}`
	if got, err := ParseSnapshotSet([]byte(v6)); err != nil || len(got) != 1 || got[0].Addr != "2001:db8::" {
		t.Fatalf("IPv6：%v %v", got, err)
	}
}

func TestParseSnapshotSetRejects(t *testing.T) {
	for name, in := range map[string]string{
		"不是 JSON":  `nope`,
		"元素没有 val": `{"nftables":[{"set":{"timeout":600,"elem":[{"elem":{"expires":5}}]}}]}`,
		"元素是数字":    `{"nftables":[{"set":{"timeout":600,"elem":[5]}}]}`,
		"地址不合法":    `{"nftables":[{"set":{"timeout":600,"elem":["not-an-ip"]}}]}`,
	} {
		if _, err := ParseSnapshotSet([]byte(in)); err == nil {
			t.Errorf("%s：应拒绝", name)
		}
	}
}

func TestParseSnapshotSetCapsFlagged(t *testing.T) {
	var elems []string
	for i := 0; i < maxFlagged+50; i++ {
		elems = append(elems, `"10.`+strconv.Itoa(i/65536)+`.`+strconv.Itoa((i/256)%256)+`.`+strconv.Itoa(i%256)+`"`)
	}
	doc := `{"nftables":[{"set":{"timeout":600,"elem":[` + strings.Join(elems, ",") + `]}}]}`
	got, err := ParseSnapshotSet([]byte(doc))
	if err != nil || len(got) != maxFlagged {
		t.Fatalf("应截到 %d：%d %v", maxFlagged, len(got), err)
	}
}

func TestParseSnapshotCounters(t *testing.T) {
	doc := `{"nftables":[{"counter":{"name":"deny_dropped","packets":11,"bytes":1}},{"counter":{"name":"scan_flagged","packets":22,"bytes":1}},{"counter":{"name":"scan_dropped","packets":33,"bytes":1}},{"counter":{"name":"other","packets":99}}]}`
	d, f, s, err := ParseSnapshotCounters([]byte(doc))
	if err != nil || d != 11 || f != 22 || s != 33 {
		t.Fatalf("计数器各归各的：%d %d %d %v", d, f, s, err)
	}
	if _, _, _, err := ParseSnapshotCounters([]byte("nope")); err == nil {
		t.Fatal("坏 JSON 应报错")
	}
}

func (e *env) scanners(t *testing.T) Snapshot {
	t.Helper()
	data, err := os.ReadFile(e.h.ScannersFile)
	if err != nil {
		t.Fatal(err)
	}
	var s Snapshot
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRunExportsSnapshot(t *testing.T) {
	e := newEnv(t)
	e.r.snap = Snapshot{
		Flagged:     []FlaggedSource{{Addr: "192.0.2.9", ExpiresSec: 500, TimeoutSec: 600}},
		DenyDropped: 4, ScanFlagged: 5, ScanDropped: 6,
	}
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := e.scanners(t)
	if len(s.Flagged) != 1 || s.Flagged[0].Addr != "192.0.2.9" || s.DenyDropped != 4 || s.ScanFlagged != 5 || s.ScanDropped != 6 || !s.At.Equal(testNow) {
		t.Fatalf("快照不对：%+v", s)
	}
	if fi, err := os.Stat(e.h.ScannersFile); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("快照应是 0644（节点要读）：%v", fi)
	}
	// 每次运行都刷新，包括输入没变不动内核的那种
	e.r.snap.ScanFlagged = 50
	e.now = e.now.Add(time.Minute)
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := e.scanners(t); s.ScanFlagged != 50 || !s.At.Equal(e.now) {
		t.Fatalf("输入没变时也应刷新快照：%+v", s)
	}
	// 没有被标记的来源时写空数组而不是 null
	e.r.snap = Snapshot{}
	e.now = e.now.Add(time.Minute)
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(e.h.ScannersFile); !strings.Contains(string(data), `"flagged":[]`) {
		t.Fatalf("空列表应写成 []：%s", data)
	}
}

func TestRunSnapshotFailureKeepsOldFileAndDoesNotFailRun(t *testing.T) {
	e := newEnv(t)
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	old := e.scanners(t)
	e.r.snapErr = errors.New("nft 读不出")
	e.now = e.now.Add(time.Minute)
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatalf("快照失败不该让运行失败：%v", err)
	}
	if got := e.scanners(t); !got.At.Equal(old.At) {
		t.Fatalf("快照失败应保留旧文件（at 变旧，节点据此判定过期）：%+v", got)
	}
	if st := e.status(t); !st.OK {
		t.Fatalf("规则应用结果不受影响：%+v", st)
	}
}

func TestRunRemovesSnapshotWhenTableGone(t *testing.T) {
	e := newEnv(t)
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := baseRules()
	r.Enabled = false
	e.writeRules(t, mustJSON(t, r))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(e.h.ScannersFile); err == nil {
		t.Fatal("内核层关闭、表不在时应删掉快照，节点据此知道没在跑")
	}
}

func TestRunNoSnapshotCallWithoutScannersFile(t *testing.T) {
	e := newEnv(t)
	e.h.ScannersFile = ""
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.r.snapCalls != 0 {
		t.Fatal("没配快照路径就不该读内核")
	}
}

// 重新应用（本机监听端口变了）时 deny 的剩余时间按「到期时刻 − 现在」重算，不会因为被重新应用而活得更久。
func TestRunReapplyRecomputesDenyTTL(t *testing.T) {
	e := newEnv(t)
	e.writeRules(t, mustJSON(t, baseRules())) // deny 198.51.100.0/24 在 600 秒后到期
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.r.applies[0], "198.51.100.0/24 timeout 600s") {
		t.Fatalf("首次应用剩余 600 秒：\n%s", e.r.applies[0])
	}
	e.now = e.now.Add(5 * time.Minute)
	e.h.Listening = func() ([]uint16, error) { return []uint16{22, 80, 9000}, nil }
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.r.applies) != 2 || !strings.Contains(e.r.applies[1], "198.51.100.0/24 timeout 300s") {
		t.Fatalf("5 分钟后重新应用应只剩 300 秒：%v", e.r.applies)
	}
	// 到期之后重新应用：条目直接不再出现
	e.now = e.now.Add(10 * time.Minute)
	e.h.Listening = func() ([]uint16, error) { return []uint16{22, 80, 9000, 9001}, nil }
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if last := e.r.applies[len(e.r.applies)-1]; strings.Contains(last, "198.51.100.0/24") {
		t.Fatalf("已到期的条目不该再写进内核：\n%s", last)
	}
}

func TestCompileSkipsExpiredAndClampsLongDeny(t *testing.T) {
	r := baseRules()
	r.Deny = []Deny{
		{Prefix: "198.51.100.0/24", ExpiresUnix: exp(0)},              // 正好到期
		{Prefix: "192.0.2.0/24", ExpiresUnix: exp(-3600)},             // 早就到期
		{Prefix: "203.0.113.0/24", ExpiresUnix: exp(1)},               // 还剩 1 秒
		{Prefix: "100.64.0.0/10", ExpiresUnix: exp(100 * 86400)},      // 远超 30 天
		{Prefix: "2001:db8::/32", ExpiresUnix: testNow.Unix() * 1000}, // 离谱的远期
	}
	c, err := r.Compile(testNow)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]time.Duration{}
	for _, e := range append(append([]DenyElem{}, c.Deny4...), c.Deny6...) {
		got[e.Prefix.String()] = e.TTL
	}
	if len(got) != 3 || got["203.0.113.0/24"] != time.Second || got["100.64.0.0/10"] != maxDenyTTL || got["2001:db8::/32"] != maxDenyTTL {
		t.Fatalf("已到期的跳过、超长的按 30 天、还剩 1 秒的保留：%v", got)
	}
}

func TestRunMissingServedAndInputsChangeOnPortsOnly(t *testing.T) {
	e := newEnv(t)
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	a := e.status(t).Inputs
	e.now = e.now.Add(time.Hour) // 时间变了，输入没变：摘要不变（deny 的剩余时间由内核计时）
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b := e.status(t).Inputs; a != b || len(e.r.applies) != 1 {
		t.Fatalf("只是时间过去不该重新应用：%d 次", len(e.r.applies))
	}
}

// --- 真 nft：标记 → 导出 ---

func TestRealNftSnapshotExportsFlaggedSourcesAndCounters(t *testing.T) {
	inNetns(t, func(t *testing.T) {
		h, write := realHelper(t, 443)
		r := Rules{Version: Version, Enabled: true, ServedPorts: []int{443}, Scan: DefaultScan()}
		write(r)
		for p := 20000; p < 20060; p++ {
			if c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(p), 200*time.Millisecond); err == nil {
				c.Close()
			}
			if c, err := net.DialTimeout("tcp", "[::1]:"+strconv.Itoa(p), 200*time.Millisecond); err == nil {
				c.Close()
			}
		}
		if err := h.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(h.ScannersFile)
		if err != nil {
			t.Fatal(err)
		}
		var s Snapshot
		if err := json.Unmarshal(data, &s); err != nil {
			t.Fatal(err)
		}
		addrs := map[string]FlaggedSource{}
		for _, f := range s.Flagged {
			addrs[f.Addr] = f
		}
		v4, ok4 := addrs["127.0.0.1"]
		if !ok4 || v4.TimeoutSec != 600 || v4.ExpiresSec <= 0 || v4.ExpiresSec > 600 {
			t.Errorf("IPv4 来源应被标记且时长为 600 秒：%+v", s.Flagged)
		}
		// ::1 取 /64 的键就是 "::"：同一个 /64 里换地址换不掉标记
		if _, ok := addrs["::"]; !ok {
			t.Errorf("IPv6 来源应以 /64 的网络地址标记：%+v", s.Flagged)
		}
		if s.ScanFlagged == 0 {
			t.Errorf("标记计数器应大于 0：%+v", s)
		}
		if s.ScanDropped != 0 || s.DenyDropped != 0 {
			t.Errorf("监视模式没有丢包：%+v", s)
		}
	})
}
