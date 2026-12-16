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
	"net/url"
	"slices"
	"strings"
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

// outEvent 是待推送的一条告警：两个渠道各记各的，没送成的下一轮重试，24 小时后放弃。
type outEvent struct {
	Alert      Alert  `json:"alert"`
	TGPending  bool   `json:"tg_pending"`
	AmpPending bool   `json:"amp_pending"`
	Direct     string `json:"direct,omitempty"` // 回执专用，核对过回滚后才重试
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

// queue 把一批翻转放进待推送；没配的渠道不排。单台节点的翻转（kind node）只记状态页与事件、不推送：
// 节点机器停机、断网、线路与后台填的配置不归开发管（xiaobai 12-12 定，根 AGENTS.md「职责划分」）；
// 版本弄坏节点由节点轮次的健康闸（gate）与面板机上的集体失联告警报。
func (n *notifier) queue(s *store, now time.Time, cs []change) {
	cs = slices.DeleteFunc(slices.Clone(cs), func(c change) bool { return c.Kind == "node" })
	if len(cs) == 0 {
		return
	}
	tg := n.cfg.TGToken != "" && n.cfg.TGChat != ""
	// 日常成功等签名回执，异常保留心跳报警（回执本身可能故障）。
	if n.cfg.ReleaseRepo != "" && len(cs) == 1 && cs[0].Kind == "upgrade" {
		_, status, _ := strings.Cut(cs[0].Message, ",")
		_, status, _ = strings.Cut(status, ",")
		if status == "ok" {
			tg = false
		}
	}
	amp := n.cfg.WebhookURL != ""
	if !tg && !amp {
		return
	}
	s.Outbox = append(s.Outbox, &outEvent{Alert: newAlert(n.cfg, now, s.downCount(), cs), TGPending: tg, AmpPending: amp})
}

// flush 逐条送；送成或过期的移出。返回还剩几条。
func (n *notifier) flush(ctx context.Context, s *store, now time.Time) int {
	keep := s.Outbox[:0]
	for _, e := range s.Outbox {
		if e.Direct != "" {
			keep = append(keep, e)
			continue
		}
		if e.TGPending && n.sendTG(ctx, e.Alert) == nil {
			e.TGPending = false
		}
		if e.AmpPending && n.sendAmp(ctx, e.Alert) == nil {
			e.AmpPending = false
		}
		if (e.TGPending || e.AmpPending) && now.Sub(e.Alert.At) < 24*time.Hour {
			keep = append(keep, e)
		}
	}
	s.Outbox = keep
	return len(keep)
}

func (n *notifier) direct(s *store, now time.Time, key, text string) {
	s.Outbox = append(s.Outbox, &outEvent{Alert: newAlert(n.cfg, now, 0, []change{{Kind: "receipt", Message: text}}), TGPending: true, Direct: key})
}

func (n *notifier) flushDirect(ctx context.Context, s *store, now time.Time, refs map[string]string) {
	s.Outbox = slices.DeleteFunc(s.Outbox, func(e *outEvent) bool {
		if e.Direct == "" {
			return false
		}
		if version, ok := strings.CutPrefix(e.Direct, "prod/"); ok {
			if refs == nil {
				return false
			}
			if refs["prod-failed/"+version] != "" || s.PanelTags["prod-failed/"+version] != "" {
				return true
			}
			if quietPanel(now) {
				return false
			}
		}
		return n.sendTG(ctx, e.Alert) == nil
	})
}

func tgText(a Alert) string {
	if len(a.Changes) == 1 {
		c := a.Changes[0]
		switch c.Kind {
		case "receipt":
			return c.Message
		case "release", "verify", "verify-error":
			return "🔴 " + c.Name + "：" + c.Message
		}
	}
	var b strings.Builder
	if a.Down > 0 {
		fmt.Fprintf(&b, "pandora 外部探测：现在 %d 项异常\n", a.Down)
	} else {
		b.WriteString("pandora 外部探测：全部恢复\n")
	}
	for _, c := range a.Changes {
		if c.State == stateDown {
			fmt.Fprintf(&b, "🔴 %s：%s\n", c.Name, c.Message)
		} else {
			fmt.Fprintf(&b, "🟢 恢复：%s\n", c.Name)
		}
	}
	if a.StatusURL != "" {
		b.WriteString("状态页：" + a.StatusURL)
	}
	return b.String()
}

func (n *notifier) sendTG(ctx context.Context, a Alert) error {
	form := url.Values{"chat_id": {n.cfg.TGChat}, "text": {tgText(a)}, "disable_web_page_preview": {"true"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://api.telegram.org/bot"+n.cfg.TGToken+"/sendMessage", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return n.do(req)
}

// sendAmp 发给值班线程的插件 webhook：Idempotency-Key 用告警 id（重试不重复），
// X-Watch-Signature 是 sha256=hex(HMAC-SHA256(WATCH_AMP_WEBHOOK_SECRET, 正文))，插件验过再用。
func (n *notifier) sendAmp(ctx context.Context, a Alert) error {
	body, err := json.Marshal(a)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.cfg.WebhookURL, bytes.NewReader(body))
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
