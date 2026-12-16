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

// 值班告警入口挂在 Amp 线程上，宿主归档后地址回 404。定时发签名 ping，不通就走 Telegram 告诉人，
// 不靠 Amp 自己报。每次 ping 都会叫醒宿主线程的 orb，所以 30 分钟一次、失败后 5 分钟一次，不再密。

var cadHook = cadence{30 * time.Minute, 5 * time.Minute}

const alertHookKey = "hook:alerts"

// hookPing 与告警同为第 1 版，插件验过签回 2xx、不开线程。
type hookPing struct {
	Version int       `json:"version"`
	Source  string    `json:"source"`
	Kind    string    `json:"kind"`
	ID      string    `json:"id"`
	At      time.Time `json:"at"`
}

// hookCheck 给一个 webhook 发一条 ping：2xx 算通，别的状态码或连不上算不通。消息里不带地址（地址就是凭据）。
func (p *prober) hookCheck(ctx context.Context) result {
	const impact = "告警叫不醒值班（prod-oncall 插件）"
	r := result{Key: alertHookKey, Kind: "hook", Name: "值班告警入口", Need: 2}
	now := p.now()
	var b [6]byte
	_, _ = rand.Read(b[:])
	ping := hookPing{Version: 1, Source: "pandora-watch", Kind: "ping",
		ID: fmt.Sprintf("watch-ping-%d-%s", now.Unix(), hex.EncodeToString(b[:])), At: now.UTC()}
	body, err := json.Marshal(ping)
	if err != nil {
		r.State, r.Message = stateDown, err.Error()
		return r
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.WebhookURL, bytes.NewReader(body))
	if err != nil {
		r.State, r.Message = stateDown, r.Name+"地址不对："+errText(err)
		return r
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", ping.ID)
	req.Header.Set("X-Watch-Signature", sign(p.cfg.WebhookSecret, body))
	resp, err := p.client.Do(req)
	if err != nil {
		r.State, r.Message = stateDown, fmt.Sprintf("%s打不通（%s），%s", r.Name, errText(err), impact)
		return r
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode/100 == 2:
		r.State = stateOK
	case resp.StatusCode == http.StatusNotFound:
		r.State, r.Message = stateDown, r.Name+"回 404：宿主线程可能被归档了，"+impact
	default:
		r.State, r.Message = stateDown, fmt.Sprintf("%s回 %d，%s", r.Name, resp.StatusCode, impact)
	}
	return r
}
