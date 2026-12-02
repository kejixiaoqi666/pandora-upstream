package fwhelper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"time"
)

// 检测快照：助手每次运行后把内核里已被标记的来源与计数器导出到 scanners.json（0644），节点（pandora 用户）读它来上报面板。
// 节点自己拿不到 CAP_NET_ADMIN，没法 `nft list`，所以只能经助手转一手。

const maxFlagged = 10000

// FlaggedSource 是内核端口扫描判定标记的一个来源。IPv6 是 /64 前缀的网络地址（检测集合按 /64 取键）。
type FlaggedSource struct {
	Addr string `json:"addr"`
	// ExpiresSec 是标记还剩多久到期；TimeoutSec 是标记的总时长。已标记多久 = TimeoutSec − ExpiresSec。
	ExpiresSec int `json:"expires_sec"`
	TimeoutSec int `json:"timeout_sec"`
}

// Snapshot 是某一刻内核里的检测状态。计数器是自表创建起的包数（表被删重建会清零）。
type Snapshot struct {
	At          time.Time       `json:"at"`
	Flagged     []FlaggedSource `json:"flagged"`
	DenyDropped uint64          `json:"deny_dropped"`
	ScanFlagged uint64          `json:"scan_flagged"`
	ScanDropped uint64          `json:"scan_dropped"`
}

// exportSnapshot 把快照写到 ScannersFile。表不在就删掉旧文件（节点据此知道内核层没在跑）；读快照失败只保留旧文件，
// 文件里的 at 会越来越旧，节点据此判定过期——快照坏了不能让规则应用的结果也跟着报错。
func (h *Helper) exportSnapshot(ctx context.Context, now time.Time) {
	if h.ScannersFile == "" {
		return
	}
	exists, err := h.Runner.TableExists(ctx)
	if err != nil {
		return
	}
	if !exists {
		_ = os.Remove(h.ScannersFile)
		return
	}
	snap, err := h.Runner.Snapshot(ctx)
	if err != nil {
		return
	}
	snap.At = now
	if snap.Flagged == nil {
		snap.Flagged = []FlaggedSource{}
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return
	}
	_ = writeFileAtomic(h.ScannersFile, append(data, '\n'), 0o644)
}

// ParseSnapshotSet 解析 `nft -j list set` 的输出里的元素。元素可以是字符串，也可以是 {"elem":{"val","timeout","expires"}}。
func ParseSnapshotSet(data []byte) ([]FlaggedSource, error) {
	var doc struct {
		Nftables []struct {
			Set *struct {
				Timeout int               `json:"timeout"`
				Elem    []json.RawMessage `json:"elem"`
			} `json:"set"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("解析 nft JSON：%w", err)
	}
	var out []FlaggedSource
	for _, item := range doc.Nftables {
		if item.Set == nil {
			continue
		}
		for _, raw := range item.Set.Elem {
			var addr string
			if err := json.Unmarshal(raw, &addr); err == nil {
				out = append(out, FlaggedSource{Addr: addr, ExpiresSec: item.Set.Timeout, TimeoutSec: item.Set.Timeout})
				continue
			}
			var obj struct {
				Elem struct {
					Val     string `json:"val"`
					Timeout *int   `json:"timeout"`
					Expires *int   `json:"expires"`
				} `json:"elem"`
			}
			if err := json.Unmarshal(raw, &obj); err != nil || obj.Elem.Val == "" {
				return nil, errors.New("nft JSON 里的元素格式不认识")
			}
			timeout := item.Set.Timeout
			if obj.Elem.Timeout != nil {
				timeout = *obj.Elem.Timeout
			}
			expires := timeout
			if obj.Elem.Expires != nil {
				expires = *obj.Elem.Expires
			}
			out = append(out, FlaggedSource{Addr: obj.Elem.Val, ExpiresSec: expires, TimeoutSec: timeout})
		}
	}
	for i := range out {
		a, err := netip.ParseAddr(out[i].Addr)
		if err != nil {
			return nil, fmt.Errorf("nft JSON 里的地址 %q 不合法", out[i].Addr)
		}
		out[i].Addr = a.String()
	}
	if len(out) > maxFlagged {
		out = out[:maxFlagged]
	}
	return out, nil
}

// ParseSnapshotCounters 解析 `nft -j list counters` 的输出，返回三个计数器的包数。
func ParseSnapshotCounters(data []byte) (denyDropped, scanFlagged, scanDropped uint64, err error) {
	var doc struct {
		Nftables []struct {
			Counter *struct {
				Name    string `json:"name"`
				Packets uint64 `json:"packets"`
			} `json:"counter"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return 0, 0, 0, fmt.Errorf("解析 nft JSON：%w", err)
	}
	for _, item := range doc.Nftables {
		if item.Counter == nil {
			continue
		}
		switch item.Counter.Name {
		case "deny_dropped":
			denyDropped = item.Counter.Packets
		case "scan_flagged":
			scanFlagged = item.Counter.Packets
		case "scan_dropped":
			scanDropped = item.Counter.Packets
		}
	}
	return denyDropped, scanFlagged, scanDropped, nil
}
