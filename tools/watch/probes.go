package main

import (
	"context"
	"crypto/subtle"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// opsHeader 与面板 httpx.OpsHeader 同名：带对了运维令牌的请求，面板的风控不判不计、行为判定不算。
const opsHeader = "X-Pandora-Ops"

const userAgent = "pandora-watch/1"

type prober struct {
	cfg    *Config
	client *http.Client
	now    func() time.Time
}

func newHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	return &http.Client{
		Timeout:   20 * time.Second,
		Transport: tr,
		// 不跟跳转：首页回 308 也要看得见
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// errText 把出错原因写成一句中文，不带地址（url.Error 里有完整链接，订阅链接带令牌）。
func errText(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	var dns *net.DNSError
	var cert x509.UnknownAuthorityError
	var host x509.HostnameError
	var inval x509.CertificateInvalidError
	var op *net.OpError
	switch {
	case errors.Is(err, context.DeadlineExceeded), os.IsTimeout(err):
		return "超时"
	case errors.As(err, &dns):
		return "域名解析失败"
	case errors.As(err, &cert), errors.As(err, &host), errors.As(err, &inval):
		return "证书无效（" + err.Error() + "）"
	case errors.As(err, &op):
		return "连接失败（" + op.Err.Error() + "）"
	}
	return err.Error()
}

func (p *prober) get(ctx context.Context, rawURL string, ops bool, limit int64) (*http.Response, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	if ops && p.cfg.OpsToken != "" {
		req.Header.Set(opsHeader, p.cfg.OpsToken)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	return resp, body, err
}

// control 看探测站自己出不出得了网：它不通时别的结论都不算，免得把自己断网报成生产故障。
func (p *prober) control(ctx context.Context) result {
	r := result{Key: "control", Kind: "control", Name: "探测站出网", Need: 3}
	resp, _, err := p.get(ctx, p.cfg.ControlURL, false, 4096)
	switch {
	case err != nil:
		r.State, r.Message = stateDown, errText(err)
	case resp.StatusCode/100 != 2:
		r.State, r.Message = stateDown, fmt.Sprintf("回 %d", resp.StatusCode)
	default:
		r.State = stateOK
	}
	return r
}

// httpCheck 打一个页面，顺带看 HTTPS 证书还剩多久（返回第二项；没走 TLS 或没连上时为 nil）。
func (p *prober) httpCheck(ctx context.Context, t HTTPTarget) (result, *result) {
	r := result{Key: "http:" + t.Name, Kind: "http", Name: t.Name, Need: 2}
	resp, body, err := p.get(ctx, t.URL, true, 2<<20)
	if err != nil {
		r.State, r.Message = stateDown, errText(err)
		return r, nil
	}
	switch {
	case resp.StatusCode != t.Status:
		r.State, r.Message = stateDown, fmt.Sprintf("回 %d（应为 %d）", resp.StatusCode, t.Status)
	case t.Contains != "" && !strings.Contains(string(body), t.Contains):
		r.State, r.Message = stateDown, "正文里没有约定的内容（页面可能被换成了错误页）"
	default:
		r.State, r.Message = stateOK, fmt.Sprintf("%d", resp.StatusCode)
	}
	if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
		return r, nil
	}
	c := certCheck(t.Name, resp.TLS.PeerCertificates[0], p.now())
	return r, &c
}

// certCheck 照 healthcheck.sh 的口径：剩余不到寿命的 1/3（最多 14 天）就报。
func certCheck(name string, crt *x509.Certificate, now time.Time) result {
	r := result{Key: "cert:" + name, Kind: "cert", Name: name + " 的证书", Need: 1}
	life := crt.NotAfter.Sub(crt.NotBefore)
	left := crt.NotAfter.Sub(now)
	limit := min(life/3, 14*24*time.Hour)
	switch {
	case left <= 0:
		r.State, r.Message = stateDown, "已过期"
	case left < limit:
		r.State, r.Message = stateDown, fmt.Sprintf("还剩 %.0f 小时到期（寿命 %.0f 天，续期没跟上）", left.Hours(), life.Hours()/24)
	default:
		r.State, r.Message = stateOK, fmt.Sprintf("还剩 %.1f 天", left.Hours()/24)
	}
	return r
}

// subCheck 带运维令牌拉一次订阅（Clash Meta 格式），返回结论与里面的真实节点（去掉信息节点）。
func (p *prober) subCheck(ctx context.Context, s SubTarget) (result, []map[string]any) {
	r := result{Key: "sub:" + s.Name, Kind: "sub", Name: "订阅（" + s.Name + "）", Need: 2}
	u, _ := url.Parse(s.URL)
	q := u.Query()
	if q.Get("flag") == "" && q.Get("target") == "" {
		q.Set("flag", "meta")
		u.RawQuery = q.Encode()
	}
	resp, body, err := p.get(ctx, u.String(), true, 16<<20)
	if err != nil {
		r.State, r.Message = stateDown, errText(err)
		return r, nil
	}
	if resp.StatusCode != http.StatusOK {
		r.State, r.Message = stateDown, fmt.Sprintf("回 %d（404 多半是链接失效或订阅域名分组变了）", resp.StatusCode)
		return r, nil
	}
	proxies, err := realProxies(body)
	switch {
	case err != nil:
		r.State, r.Message = stateDown, "订阅内容解析不了："+err.Error()
	case len(proxies) == 0:
		r.State, r.Message = stateDown, "订阅里没有可用节点（探测账号的订阅过期、被停用，或权限组里没有节点）"
	default:
		r.State, r.Message = stateOK, fmt.Sprintf("%d 个节点", len(proxies))
	}
	return r, proxies
}

// realProxies 取 Clash 配置里的 proxies，去掉信息节点（面板写成 127.0.0.1:1 的 Shadowsocks）与没名字的。
func realProxies(body []byte) ([]map[string]any, error) {
	var doc struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(body, &doc); err != nil {
		return nil, errors.New("不是 YAML")
	}
	out := doc.Proxies[:0]
	for _, px := range doc.Proxies {
		name, _ := px["name"].(string)
		info := fmt.Sprint(px["server"]) == "127.0.0.1" && fmt.Sprint(px["port"]) == "1"
		if name == "" || info {
			continue
		}
		out = append(out, px)
	}
	return out, nil
}

// beat 与 hb.go 里存的同形。
type beat struct {
	Samples    string    `json:"samples,omitempty"`
	ReceivedAt time.Time `json:"received_at"`
	Status     string    `json:"status"`
	Problems   int       `json:"problems"`
	Maint      string    `json:"maint,omitempty"` // 变更进行中（panel、node-wave）
	Gate       string    `json:"gate,omitempty"`  // 节点轮次健康闸：ok、hold（暂停放量）、bad；没有轮次时空
	Rechecking bool      `json:"rechecking,omitempty"`
	GateOnly   bool      `json:"gate_only,omitempty"`
	GateServer string    `json:"gate_server,omitempty"` // 判坏或暂停的服务器 id，逗号分隔，至多 5 个；健康闸没跑时空
	GateCount  int       `json:"gate_count,omitempty"`  // 判坏或暂停的总台数，超过 5 台时才有
	Errs       string    `json:"errs,omitempty"`        // 新出现或变多的报错标签 err-<12 位>，逗号分隔；没有时空
	Round      string    `json:"round,omitempty"`       // 24 小时内收轮（升完）的节点端版本；没有时空
	Progress   string    `json:"progress,omitempty"`    // 轮次进度：版本,第几步,绿灯分钟,下一步 epoch 秒；没有轮次时空
	Upgrade    string    `json:"upgrade,omitempty"`     // 24 小时内面板升级或回滚的结果：单元名,版本,结局；没有时空
	Freeze     string    `json:"freeze,omitempty"`      // 面板发布冻结：种类,版本,冻结号；没冻结时空
	Digest     string    `json:"digest,omitempty"`      // alert 时这一轮问题集合的摘要（12 位十六进制，不含原文）；旧版巡检不带
}

// progressText 把心跳里的轮次进度写成状态页上的一句；形状不对（hb 已校验过）或没有时空。
func progressText(p string) string {
	f := strings.Split(p, ",")
	if len(f) != 4 {
		return ""
	}
	s := "节点端 " + f[0] + " 第 " + f[1] + "/4 步"
	if f[1] == "0" {
		s = "节点端 " + f[0] + " 刚开轮"
	}
	s += "，这一步绿了 " + f[2] + " 分钟"
	if sec, err := strconv.ParseInt(f[3], 10, 64); err == nil && sec > 0 {
		s += "，下一步约 " + time.Unix(sec, 0).In(shanghai).Format("01-02 15:04")
	} else {
		s += "，下一步时刻待定（正在下发或等结局）"
	}
	return s
}

// heartbeatLate 是多久收不到心跳算失联：生产每 10 分钟（加至多 90 秒随机延迟）发一次，容忍丢一次。
const heartbeatLate = 25 * time.Minute

// heartbeatCheck 读心跳接收应用记下的最后一次心跳。接收端没有记录时给 unknown（待定），不报警：生产还没升级到带心跳的
// 版本、deploy.env 还没配，或接收端的记录被清了；生产每 10 分钟发一次，下一次到了就有结论。
// 同时回读到的心跳（新鲜的才回，读不到或超过 heartbeatLate 时为零值），给 maint 与健康闸用。
func (p *prober) heartbeatCheck(ctx context.Context) (result, beat) {
	r := result{Key: "heartbeat", Kind: "heartbeat", Name: "生产机心跳", Need: 1}
	resp, body, err := p.get(ctx, p.cfg.HeartbeatBase+"/hb/"+p.cfg.HeartbeatToken, false, 4096)
	if err == nil && resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("回 %d", resp.StatusCode)
	}
	var b beat
	if err == nil {
		err = json.Unmarshal(body, &b)
	}
	if err != nil {
		// 接收端是我们自己的应用：连续 3 次读不到也报，不然死人开关自己瞎了没人知道
		r.State, r.Message, r.Need = stateDown, "读不到心跳接收端："+errText(err), 3
		return r, beat{}
	}
	if b.ReceivedAt.IsZero() {
		r.State, r.Message = stateUnknown, "还没收到过心跳"
		return r, beat{}
	}
	age := p.now().Sub(b.ReceivedAt)
	if age >= 3*time.Minute {
		b.Rechecking = false // 到期心跳漏送也不能把上一次的静默一直沿用下去
	}
	switch {
	case age > heartbeatLate:
		r.State, r.Message = stateDown, fmt.Sprintf("生产机 %.0f 分钟没发心跳（整机宕机、断网或巡检停了）", age.Minutes())
	case b.Status != "ok" && !b.GateOnly:
		r.State, r.Message = stateDown, fmt.Sprintf("生产机内部巡检报 %d 个问题（详情用 check.sh 看）", b.Problems)
	default:
		r.State, r.Message = stateOK, fmt.Sprintf("%.0f 分钟前", age.Minutes())
	}
	if age > heartbeatLate {
		return r, beat{}
	}
	return r, b
}

// gateResult 把心跳里节点轮次健康闸的结论变成一项检查（kind gate）。判坏一次就推，变更进行中也推：
// 面板机负责复查与退回，消息只报告状态，迟到或重复投递都不指挥下一步。
// 心跳里没有 gate（没有进行中的轮次）时：之前是 down 就记恢复，否则不出结论。
func gateResult(b beat, prev string) (result, bool) {
	r := result{Key: "gate", Kind: "gate", Name: "节点轮次健康闸", Need: 1}
	switch {
	case b.Gate == "bad" && b.GateServer != "":
		r.State, r.Message = stateDown, "健康闸判坏：服务器 "+gateServers(b)+"（面板机负责定向退回，进度见 node-upgrade.sh round-status）"
	case b.Gate == "bad":
		r.State, r.Message = stateDown, "健康闸 5 分钟没跑（值班：node-upgrade.sh round-status，会重新拉起定时器）"
	case b.Gate == "hold" && b.Rechecking && prev != stateDown:
		r.State, r.Message = stateUnknown, "节点放量暂停：单台真连失败，面板机自动复查中"
	case b.Gate == "hold":
		r.State, r.Message = stateDown, "节点放量暂停：服务器 "+gateServers(b)+"（面板机持续复查，原因见 node-upgrade.sh round-status）"
	case b.Gate == "ok":
		r.State, r.Message = stateOK, "轮次进行中，健康闸正常"
		if p := progressText(b.Progress); p != "" {
			r.Message = p + "；健康闸正常"
		}
	case prev == stateDown && !b.ReceivedAt.IsZero():
		r.State, r.Message = stateOK, "没有进行中的轮次"
	default:
		return r, false
	}
	if r.State == stateDown {
		r.Gate = &gateIncident{Bad: b.Gate == "bad" && b.GateServer != "", Stale: b.Gate == "bad" && b.GateServer == "", Count: b.GateCount}
		if b.GateServer != "" {
			r.Gate.Servers = strings.Split(b.GateServer, ",")
		}
	}
	return r, true
}

// gateServers 列心跳里的至多 5 台；更多时写总数（全部名单 round-stop、round-status 在面板机上自己读，不靠心跳）。
func gateServers(b beat) string {
	if b.GateCount > len(strings.Split(b.GateServer, ",")) {
		return b.GateServer + " 等 " + strconv.Itoa(b.GateCount) + " 台（全部见 node-upgrade.sh round-status）"
	}
	return b.GateServer
}

// tokenOK 常量时间比较令牌；配置的令牌短于 32 字节一律不认。
func tokenOK(got, want string) bool {
	if len(want) < 32 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}
