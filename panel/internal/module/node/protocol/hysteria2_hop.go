package protocol

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

// MaxHy2HopPorts 是端口跳跃最多的额外端口数（不含主端口）：节点端每个跳跃端口原生绑一个 UDP socket，
// 不靠外部 DNAT（用户 2026-11-11 定这批先限 64，DNAT 模式另做）。
const MaxHy2HopPorts = 64

// Hy2HopPorts 解析 hysteria2 的 hop_ports（如 "20000-20010,20020"）：返回去重、去掉主端口后的端口，按出现顺序。
// 空串回 nil。格式不对、区间倒置、端口越界或超过 MaxHy2HopPorts 个都回错误（中文，可直接给后台看）。
// 面板校验、同机端口门禁都用它，与节点端 pdnd/kernel 的解析同口径。
func Hy2HopPorts(raw string, mainPort int) ([]int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	seen := map[int]bool{}
	var out []int
	add := func(p int) error {
		if p == mainPort || seen[p] {
			return nil
		}
		if len(out) >= MaxHy2HopPorts {
			return errors.New("端口跳跃最多 " + strconv.Itoa(MaxHy2HopPorts) + " 个端口（不含主端口）")
		}
		seen[p] = true
		out = append(out, p)
		return nil
	}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, errors.New("端口跳跃范围包含空端口项")
		}
		lo, hi := part, part
		if a, b, found := strings.Cut(part, "-"); found {
			lo, hi = strings.TrimSpace(a), strings.TrimSpace(b)
		}
		start, err1 := strconv.Atoi(lo)
		end, err2 := strconv.Atoi(hi)
		if err1 != nil || err2 != nil || start < 1 || end > 65535 || start > end {
			return nil, errors.New("端口跳跃范围格式错误：应为 1–65535 的端口或区间（如 20000-20050 或 20000,20005）")
		}
		if end-start >= 65535 {
			return nil, errors.New("端口跳跃范围格式错误")
		}
		for p := start; p <= end; p++ {
			if err := add(p); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// Hy2HopInterval 解析 hop_interval（Go 时长写法，如 30s、1m）：5 秒到 1 小时、整秒。空串回 0。
// 整秒是因为 mihomo 的 hop-interval 只认秒数（adapter/outbound/hysteria2.go 按无符号整数区间解析）。
func Hy2HopInterval(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 5*time.Second || d > time.Hour || d%time.Second != 0 {
		return 0, errors.New("跳跃间隔必须是 5s 到 1h 之间的整秒（如 30s 或 1m）")
	}
	return d, nil
}

// NodeHopPorts 取节点存储形状协议配置里的 hysteria2 跳跃端口（Hy2HopPorts 口径）。
// 别的协议、没填、或存量值解析不了都回 nil：入库前 Validate 已拦过，这里只给同机端口门禁读。
func NodeHopPorts(nodeType string, raw json.RawMessage, mainPort int) []int {
	if t := CanonicalType(nodeType); (t != "hysteria2" && t != "hy3") || len(raw) == 0 {
		return nil
	}
	var cfg struct {
		HopPorts string `json:"hop_ports"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return nil
	}
	ports, err := Hy2HopPorts(cfg.HopPorts, mainPort)
	if err != nil {
		return nil
	}
	return ports
}
