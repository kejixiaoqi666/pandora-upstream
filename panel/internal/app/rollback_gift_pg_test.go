package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 只由 rollback-compat 单独运行。新版真路由造数，两次 serve 共用同一个进程专用库和会话。
func TestRollbackGiftCards(t *testing.T) {
	current := os.Getenv("ROLLBACK_NEW_BIN")
	if current == "" {
		t.Skip("仅回滚兼容检查运行")
	}
	candidate := os.Getenv("ROLLBACK_CANDIDATE_BIN")
	dsn, err := url.Parse(os.Getenv("PANDORA_TEST_DATABASE_URL"))
	if !filepath.IsAbs(current) || !filepath.IsAbs(candidate) || err != nil || dsn.Path == "" {
		t.Fatal("需要两个程序的绝对路径与维护库")
	}
	e := giftSetup(t)
	s := e.s
	payload := fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","count":1}`, e.planID, e.priceID)
	before := e.balance(e.resUID)
	if st, _ := s.api(s.pub, e.resTok, http.MethodPost, "/v1/me/reseller/open", payload); st != 201 && st != 200 {
		t.Fatalf("普通开通 HTTP %d", st)
	}
	var ordinary, gift, db string
	s.scan(`SELECT id::text,current_database() FROM subscriptions WHERE user_id=? AND reseller AND NOT gift_card`, []any{e.resUID}, &ordinary, &db)
	ids, unit := e.open(e.resTok, 1)
	status, codes := e.reveal(e.resTok, ids[0])
	if status != 200 || codes[ids[0]] == "" {
		t.Fatalf("取卡 HTTP %d", status)
	}
	pwd := randHex(24)
	status, body := e.redeem(codes[ids[0]], pwd)
	var h holding
	if status != 200 || json.Unmarshal([]byte(body), &h) != nil || h.Link == "" || h.HolderID == "" {
		t.Fatalf("兑换 HTTP %d", status)
	}
	s.scan(`SELECT subscription_id::text FROM reseller_gift_cards WHERE id=? AND redeemed_at IS NOT NULL`, []any{ids[0]}, &gift)
	if ordinary == "" || gift == "" || ordinary == gift || db == "" || unit != 800 || e.balance(e.resUID) != before-2*unit {
		t.Fatal("普通订阅、礼品卡或两笔扣款不符")
	}
	e.release(false)
	entries := s.count(`SELECT count(*) FROM ledger_entries`)
	dsn.Path = "/" + db
	t.Setenv("PANDORA_DATABASE_URL", dsn.String())
	t.Setenv("PANDORA_DATABASE_MIGRATION_URL", "")
	t.Setenv("PANDORA_REDIS_URL", "redis://"+s.mr.Addr()+"/0")
	hb := fmt.Sprintf(`{"holder_id":%q,"password":%q}`, h.HolderID, pwd)
	for _, phase := range []struct{ name, bin string }{{"candidate", candidate}, {"again", current}} {
		t.Run(phase.name, func(t *testing.T) {
			call := serveRollbackGift(t, phase.bin, e.resTok)
			const root = "/v1/me/reseller/subscriptions"
			list := call(root, "", 200)
			var page struct {
				Items []struct{ ID, Link string }
				Total int
			}
			if json.Unmarshal(list, &page) != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != ordinary || page.Items[0].Link == "" || strings.Contains(string(list), gift) || strings.Contains(string(list), h.Link) {
				t.Error("分销列表应只含普通订阅，不能泄露客户数据")
			}
			call(root+"/"+ordinary+"/rotate", `{}`, 200)
			call("/v1/me/reseller/gift-cards/open", payload, 503)
			for _, op := range []string{"rotate", "destroy"} {
				call(root+"/"+gift+"/"+op, `{}`, 404)
			}
			const holder = "/v1/redeem/holder"
			var got holding
			if json.Unmarshal(call(holder, hb, 200), &got) != nil || got.HolderID != h.HolderID || got.Link != h.Link {
				t.Error("客户无法查回原订阅")
			}
			var next holding
			if json.Unmarshal(call(holder+"/rotate", hb, 200), &next) != nil || next.HolderID != h.HolderID || next.Link == "" || next.Link == h.Link {
				t.Error("客户换链失败")
			} else {
				h = next // 再升必须能读到候选程序换出的链接。
			}
		})
		if e.balance(e.resUID) != before-2*unit || s.count(`SELECT count(*) FROM ledger_entries`) != entries {
			t.Errorf("%s: 余额或分录发生变化", phase.name)
		}
		s.assertLedgerBalanced()
	}
}

// 不打印子进程日志、请求或响应（含卡密和订阅链接）。每次请求只发送一种身份。
func serveRollbackGift(t *testing.T, bin, token string) func(string, string, int) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, "serve")
	if err := cmd.Start(); err != nil {
		t.Fatal("serve 启动失败")
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	client := http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.Cleanup(client.CloseIdleConnections)
	const base = "http://127.0.0.1:9000"
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("serve 未就绪")
		}
		if resp, err := client.Get(base + "/readyz"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
	}
	return func(path, body string, want int) []byte {
		t.Helper()
		method := http.MethodGet
		if body != "" {
			method = http.MethodPost
		}
		req, err := http.NewRequestWithContext(t.Context(), method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal("构造请求失败")
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", uuid.NewString())
		if strings.HasPrefix(path, "/v1/redeem/") {
			req.Host = "rsub.example.test"
		} else {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal("请求失败")
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Errorf("%s HTTP %d，期望 %d", filepath.Base(path), resp.StatusCode, want)
		}
		return data
	}
}
