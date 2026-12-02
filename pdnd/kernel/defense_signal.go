package kernel

// 防御层的信号目录（docs/node-defense/DESIGN.md 第 4 节）。
//
// 每个适配器的连接失败都经过 reportAdapterConnErrorAddr 这一个漏斗，所以信号在那里统一产生，
// 而不是在各协议里各写一份计数。场景编号固定，权重集中在这里；以后上报面板（P2）用的也是这些编号。

import (
	"context"
	"errors"
	"github.com/aegispanel/nodeagent/kernel/base"
	"net"
	"net/netip"
	"sync/atomic"

	"github.com/aegispanel/nodeagent/internal/reality"
)

// Scenario 是信号场景。编号写进上报协议后不能改，只能追加。
type Scenario uint8

const (
	ScenarioNone               Scenario = iota
	ScenarioRealityReject               // REALITY 认证判定前被拒（探测、错 SNI、错公钥、明文 HTTP）
	ScenarioTLSGarbage                  // TLS 握手失败、第一条记录不像 TLS
	ScenarioHandshakeReset              // 握手中途被对端重置或截断
	ScenarioSlowHandshake               // 握手超时
	ScenarioProtocolGarbage             // 握手之后协议层读不出合法请求
	ScenarioAuthFail                    // 凭据不对（UUID、密码、PSK、token）
	ScenarioReplayHit                   // 重放过滤命中
	ScenarioFallbackAbuse               // 回落通道撞上字节或时长上限
	ScenarioMultiPort                   // 同一来源在短时间内对多个入站失败
	ScenarioHandshakeThrottled          // 握手并发超限被拒（记录处置本身）
	ScenarioSynScan                     // 内核层（nft）判定的端口扫描，由 defense_fw_run.go 读助手快照后发出
	ScenarioScannerFP                   // ClientHello 指纹命中已知扫描工具（defense_fp.go），只是信号，不单独处置
	numScenarios
)

var scenarioNames = [numScenarios]string{
	"none", "reality_reject", "tls_garbage", "handshake_reset", "slow_handshake",
	"protocol_garbage", "auth_fail", "replay_hit", "fallback_abuse", "multi_port", "handshake_throttled", "syn_scan",
	"scanner_fp",
}

// scenarioWeights 是每个场景一次信号加多少分。分数按 10 分钟半衰期衰减，
// 达到 sourceDegradeFails（30）进 L2，达到 sourceTarpitScore（100）进 L3。
// syn_scan 一次就到 L2：内核已经把它标成扫描器，同一来源再来连服务端口就按 L2 限制（只限未认证连接）。
// scanner_fp 一次 15 分：枚举类工具（nmap 的 ssl-enum-ciphers）每探一轮就发几十个 ClientHello，第二次命中就到 L2；
// 单次命中不限制，因为指纹只说明「用了这类工具」，不说明这个来源就是敌意的。
var scenarioWeights = [numScenarios]float64{
	0, 1, 1, 0.5, 0.5, 1, 2, 5, 10, 15, 0, 30, 15,
}

var scenarioCounts [numScenarios]atomic.Int64

// scenarioFor 把一条连接错误映射成信号场景。不是敌意行为的（设备数超限、上游不通）返回 ScenarioNone。
func scenarioFor(ev ConnError) Scenario {
	if ev.Err == nil {
		return ScenarioNone
	}
	var rejected *reality.RejectedError
	if errors.As(ev.Err, &rejected) {
		return ScenarioRealityReject
	}
	if errors.Is(ev.Err, errSourceThrottled) {
		return ScenarioHandshakeThrottled
	}
	if errors.Is(ev.Err, context.Canceled) {
		return ScenarioNone
	}
	category := base.ClassifyConnError(ev.Err)
	switch category {
	case base.ConnErrLimit, base.ConnErrUpstream:
		return ScenarioNone
	case base.ConnErrAuth:
		var replayed *base.ReplayedError
		if errors.As(ev.Err, &replayed) {
			return ScenarioReplayHit
		}
		return ScenarioAuthFail
	}
	if ev.Stage == StageTLSHandshake {
		switch category {
		case base.ConnErrTimeout:
			return ScenarioSlowHandshake
		case base.ConnErrReset, base.ConnErrTruncated:
			return ScenarioHandshakeReset
		}
		return ScenarioTLSGarbage
	}
	switch category {
	case base.ConnErrTimeout:
		return ScenarioSlowHandshake
	case base.ConnErrReset, base.ConnErrTruncated:
		return ScenarioHandshakeReset
	}
	return ScenarioProtocolGarbage
}

// signalExtra 是一条信号除场景之外的细分信息，只进上报桶，不参与评分。
type signalExtra struct {
	// detail 是场景子原因（reality_reject 的 RejectDetail），0 = 没有细分。
	detail uint8
	// cred 是这次失败用的凭据哈希（auth_fail），hasCred 为假表示拿不到凭据。
	cred    uint16
	hasCred bool
}

// signalExtraOf 从错误链里取子原因与凭据哈希。
func signalExtraOf(err error) signalExtra {
	var x signalExtra
	var rejected *reality.RejectedError
	if errors.As(err, &rejected) {
		x.detail = uint8(rejected.Detail)
	}
	var attempt *base.AuthAttemptError
	if errors.As(err, &attempt) {
		x.cred, x.hasCred = attempt.Hash(), true
	}
	return x
}

// emitSignal 把一条连接错误变成信号交给引擎。放在连接失败漏斗里，必须不阻塞、不 panic。
func emitSignal(ev ConnError) {
	sc := scenarioFor(ev)
	if sc == ScenarioNone {
		return
	}
	defaultSourceGuard.signalEx(ev.Remote, sc, ev.Tag, signalExtraOf(ev.Err))
}

// addrKey 把对端地址变成来源键：IPv4 单地址、IPv6 取 /64（与设备口径 core.DeviceKey 一致）。
// udp 为真表示来源在握手校验前可伪造（I10），只用于观察。不是 IP（管道、unix 套接字）返回 ok=false。
func addrKey(addr net.Addr) (key netip.Addr, udp bool, ok bool) {
	var ip netip.Addr
	switch a := addr.(type) {
	case nil:
		return netip.Addr{}, false, false
	case *net.TCPAddr:
		ip, ok = netip.AddrFromSlice(a.IP)
	case *net.UDPAddr:
		ip, ok = netip.AddrFromSlice(a.IP)
		udp = true
	default:
		ap, err := netip.ParseAddrPort(addr.String())
		if err != nil {
			return netip.Addr{}, false, false
		}
		ip, ok = ap.Addr(), true
	}
	if !ok {
		return netip.Addr{}, false, false
	}
	return normalizeKey(ip), udp, true
}

func normalizeKey(ip netip.Addr) netip.Addr {
	ip = ip.Unmap().WithZone("")
	if ip.Is6() {
		if p, err := ip.Prefix(64); err == nil {
			return p.Addr()
		}
	}
	return ip
}

// tagHash 是入站标签的 FNV-1a，用来在不分配的前提下数「碰了几个不同入站」。
func tagHash(tag string) uint32 {
	h := uint32(2166136261)
	for i := 0; i < len(tag); i++ {
		h ^= uint32(tag[i])
		h *= 16777619
	}
	return h
}
