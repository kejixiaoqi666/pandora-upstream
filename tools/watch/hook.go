package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// 插件 webhook 体检：值班告警入口（WATCH_AMP_WEBHOOK_URL）与交升级入口（WATCH_HANDOFF_URL）都挂在 Amp 线程上，
// 宿主线程被归档后地址回 404，告警与交接整条路悄悄断掉。这里定时发一条签好名的 ping，不通就走 Telegram 告诉人，
// 不靠 Amp 自己报。每次 ping 都会叫醒宿主线程的 orb，所以 30 分钟一次、失败后 5 分钟一次，不再密。

var cadHook = cadence{30 * time.Minute, 5 * time.Minute}

// hookTarget 是一个要体检的插件 webhook：source 与 header 跟真实推送一致（插件按它们验签、分流）。
type hookTarget struct {
	Key, Name   string
	URL, Secret string
	Source      string // 正文里的 source
	Header      string // 签名放在哪个请求头
	Breaks      string // 断了会坏什么，写进告警
}

// hooks 是配置了的 webhook；没配的不查。
func (c *Config) hooks() []hookTarget {
	var out []hookTarget
	if c.WebhookURL != "" {
		out = append(out, hookTarget{Key: "hook:alerts", Name: "值班告警入口", URL: c.WebhookURL, Secret: c.WebhookSecret,
			Source: "pandora-watch", Header: "X-Watch-Signature", Breaks: "告警叫不醒值班"})
	}
	if c.HandoffURL != "" {
		out = append(out, hookTarget{Key: "hook:handoff", Name: "交升级入口", URL: c.HandoffURL, Secret: c.HandoffSecret,
			Source: "pandora-release", Header: "X-Release-Signature", Breaks: "交接与兜底会断"})
	}
	return out
}

// hookPing 是 ping 的正文：与告警、交接同为第 1 版，kind 是 ping，插件验过签回 2xx、不开线程。
type hookPing struct {
	Version int       `json:"version"`
	Source  string    `json:"source"`
	Kind    string    `json:"kind"`
	ID      string    `json:"id"`
	At      time.Time `json:"at"`
}

// hookCheck 给一个 webhook 发一条 ping：2xx 算通，别的状态码或连不上算不通。消息里不带地址（地址就是凭据）。
func (p *prober) hookCheck(ctx context.Context, h hookTarget) result {
	r := result{Key: h.Key, Kind: "hook", Name: h.Name, Need: 2}
	now := p.now()
	var b [6]byte
	_, _ = rand.Read(b[:])
	ping := hookPing{Version: 1, Source: h.Source, Kind: "ping",
		ID: fmt.Sprintf("watch-ping-%d-%s", now.Unix(), hex.EncodeToString(b[:])), At: now.UTC()}
	body, err := json.Marshal(ping)
	if err != nil {
		r.State, r.Message = stateDown, err.Error()
		return r
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, bytes.NewReader(body))
	if err != nil {
		r.State, r.Message = stateDown, h.Name+"地址不对："+errText(err)
		return r
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", ping.ID)
	req.Header.Set(h.Header, sign(h.Secret, body))
	resp, err := p.client.Do(req)
	if err != nil {
		r.State, r.Message = stateDown, fmt.Sprintf("%s打不通（%s），%s（prod-oncall 插件）", h.Name, errText(err), h.Breaks)
		return r
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode/100 == 2:
		r.State = stateOK
	case resp.StatusCode == http.StatusNotFound:
		r.State, r.Message = stateDown, fmt.Sprintf("%s回 404：宿主线程可能被归档了，%s（prod-oncall 插件）", h.Name, h.Breaks)
	default:
		r.State, r.Message = stateDown, fmt.Sprintf("%s回 %d，%s（prod-oncall 插件）", h.Name, resp.StatusCode, h.Breaks)
	}
	return r
}
