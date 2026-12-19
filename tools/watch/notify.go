package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// Alert 是推给值班线程（Amp 插件 webhook）的正文，版本 1，见 README「告警 JSON」。
// 一轮探测里翻转的几项合成一条；Down 是推送这一刻还在异常的项数。
type Alert struct {
	Version   int       `json:"version"`
	Source    string    `json:"source"`
	ID        string    `json:"id"`
	At        time.Time `json:"at"`
	StatusURL string    `json:"status_url"`
	Down      int       `json:"down"`
	Changes   []change  `json:"changes"`
}

// outEvent 是待推送的一条告警：主入口、备用入口各记各的，没送成的下一轮重试，24 小时后放弃。
type outEvent struct {
	Alert           Alert `json:"alert"`
	AmpPending      bool  `json:"amp_pending"`
	FallbackPending bool  `json:"fallback_pending,omitempty"`
}

type notifier struct {
	cfg    *Config
	client *http.Client
}

func newAlert(cfg *Config, now time.Time, down int, cs []change) Alert {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return Alert{
		Version: 1, Source: "pandora-watch",
		ID:        fmt.Sprintf("watch-%d-%s", now.Unix(), hex.EncodeToString(b[:])),
		At:        now.UTC(),
		StatusURL: cfg.StatusURL,
		Down:      down,
		Changes:   cs,
	}
}

// queue 把一批翻转放进待推送；没配的入口不排。单台节点的翻转（kind node）只记状态页与事件、不推送：
// 节点机器停机、断网、线路与后台填的配置不归开发管（xiaobai 12-12 定，根 AGENTS.md「职责划分」）；
// 版本弄坏节点由节点轮次的健康闸（gate）与面板机上的集体失联告警报。
// 主入口（hook:alerts）自己的翻转推给备用入口（主入口不通时推给它也收不到，见 hook.go）；没配备用入口时照旧推主入口。
// 备用入口的翻转单独一条推主入口：插件对只含入口翻转的告警只 notify_user，和别的项合在一起会被当成普通告警开值班线程。
func (n *notifier) queue(s *store, now time.Time, cs []change) {
	var main, hooks, fallback []change
	for _, c := range cs {
		switch {
		case c.Kind == "node":
		case c.Check == alertHookKey && n.cfg.FallbackURL != "":
			fallback = append(fallback, c)
		case c.Kind == "hook":
			hooks = append(hooks, c)
		default:
			main = append(main, c)
		}
	}
	for _, group := range [][]change{main, hooks} {
		if len(group) > 0 && n.cfg.WebhookURL != "" {
			s.Outbox = append(s.Outbox, &outEvent{Alert: newAlert(n.cfg, now, s.downCount(), group), AmpPending: true})
		}
	}
	if len(fallback) > 0 {
		s.Outbox = append(s.Outbox, &outEvent{Alert: newAlert(n.cfg, now, s.downCount(), fallback), FallbackPending: true})
	}
}

// flush 逐条送；送成或过期的移出。返回还剩几条。
func (n *notifier) flush(ctx context.Context, s *store, now time.Time) int {
	keep := s.Outbox[:0]
	for _, e := range s.Outbox {
		if e.AmpPending && n.sendAmp(ctx, n.cfg.WebhookURL, e.Alert) == nil {
			e.AmpPending = false
		}
		if e.FallbackPending && n.sendAmp(ctx, n.cfg.FallbackURL, e.Alert) == nil {
			e.FallbackPending = false
		}
		if (e.AmpPending || e.FallbackPending) && now.Sub(e.Alert.At) < 24*time.Hour {
			keep = append(keep, e)
		}
	}
	s.Outbox = keep
	return len(keep)
}

// sendAmp 发给值班插件的一个 webhook：Idempotency-Key 用告警 id（重试不重复），
// X-Watch-Signature 是 sha256=hex(HMAC-SHA256(WATCH_AMP_WEBHOOK_SECRET, 正文))，插件验过再用。
func (n *notifier) sendAmp(ctx context.Context, url string, a Alert) error {
	body, err := json.Marshal(a)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", a.ID)
	req.Header.Set("X-Watch-Signature", sign(n.cfg.WebhookSecret, body))
	return n.do(req)
}

func sign(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func (n *notifier) do(req *http.Request) error {
	resp, err := n.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("回 %d", resp.StatusCode)
	}
	return nil
}
