package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

func buildDNSQuery(t *testing.T, name string, qtype dnsmessage.Type) []byte {
	t.Helper()
	n, err := dnsmessage.NewName(name)
	if err != nil {
		t.Fatal(err)
	}
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 0x1234, RecursionDesired: true})
	if err := b.StartQuestions(); err != nil {
		t.Fatal(err)
	}
	if err := b.Question(dnsmessage.Question{Name: n, Type: qtype, Class: dnsmessage.ClassINET}); err != nil {
		t.Fatal(err)
	}
	raw, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestExternalIntegrationsAndGuardSpoofingDeepHunt 覆盖任务卡第 3 块：
// 1. DoH（/:prefix/:token/dns-query）权限隔离（有效/过期/停用/封禁/吊销/站点密钥吊销）+ 畸形/超大 DNS 报文；
// 2. Telegram HTTP webhook 未配置 secret 时必回 401；
// 3. 防御中心（security）头部伪造（X-Forwarded-For / CF-Connecting-IP）不会误封无辜用户 IP。
func TestExternalIntegrationsAndGuardSpoofingDeepHunt(t *testing.T) {
	s := newStack(t)
	testkit.Truncate(t, s.db, append(append([]string(nil), deepHuntBillingTables...),
		"node_cover_hosts", "subscription_doh_keys", "guard_rules",
	)...)

	_, admTok := s.admin()
	gw := newFakeGateway(t)
	epayCode := s.epayProvider(gw.srv.URL)

	// ---- 1) Telegram HTTP webhook 未配置 secret 必须回 401 ----
	t.Run("TelegramWebhookHTTPRejectsWithoutSecret", func(t *testing.T) {
		code, _ := s.do(s.pub, http.MethodPost, "/v1/webhooks/telegram", `{"update_id":1}`, nil)
		if code != http.StatusUnauthorized {
			t.Fatalf("POST /v1/webhooks/telegram without secret: got %d, want 401", code)
		}
		code2, _ := s.do(s.pub, http.MethodPost, "/v1/webhooks/telegram", `{"update_id":1}`,
			map[string]string{"X-Telegram-Bot-Api-Secret-Token": "forged"})
		if code2 != http.StatusUnauthorized {
			t.Fatalf("POST /v1/webhooks/telegram with forged secret when disabled: got %d, want 401", code2)
		}
	})

	// ---- 2) DoH 认证状态隔离 + 畸形/超大报文 ----
	t.Run("DoHAuthIsolationAndMalformedOversized", func(t *testing.T) {
		planID, priceID := s.planWithServingNode(1000)
		// 将该套餐绑定节点的入口改为公网文档 IP 并登记伪装域名
		const entryIP = "203.0.113.55"
		const coverHost = "cover-b3.example.test"
		s.exec(`UPDATE nodes SET server_host = ? WHERE id IN (
			SELECT m.node_id FROM node_pool_members m JOIN plan_node_pools p ON p.pool_id = m.pool_id WHERE p.plan_id = ?)`, entryIP, planID)
		s.exec(`INSERT INTO node_cover_hosts (address, cover_host) VALUES (?, ?)`, entryIP, coverHost)

		// 开启默认订阅域名组以便旋转拿真实 prefix/token
		if st, b := s.api(s.adm, admTok, http.MethodPut, "/v1/subscription-domains",
			`{"groups":[{"name":"DoH默认组","is_default":true,"domains":[{"base_url":"https://sub-b3.example.test","weight":10}]}]}`); st != http.StatusOK {
			t.Fatalf("save sub domains: %d %s", st, b)
		}

		uID, uTok := s.userWithIP("198.51.100.61")
		_, outNo := s.buyAndPay(uTok, planID, priceID, epayCode)
		if st, b := s.epayCallback(epayCode, "TR-DOH-1", outNo, 1000); st != http.StatusOK {
			t.Fatalf("activate doh sub: %d %s", st, b)
		}
		var subID uuid.UUID
		s.scan(`SELECT id FROM subscriptions WHERE user_id = ? LIMIT 1`, []any{uID}, &subID)
		stRot, bRot := s.api(s.pub, uTok, http.MethodPost, "/v1/me/subscriptions/"+subID.String()+"/rotate", `{}`)
		if stRot != http.StatusOK {
			t.Fatalf("rotate sub: %d %s", stRot, bRot)
		}
		link := decode[struct {
			URL  string `json:"url"`
			Link string `json:"link"`
		}](t, bRot)
		rawLink := link.URL
		if rawLink == "" {
			rawLink = link.Link
		}
		parts := strings.Split(strings.TrimRight(rawLink, "/"), "/")
		prefix, token := parts[len(parts)-2], parts[len(parts)-1]
		dohPath := "/" + prefix + "/" + token + "/dns-query"

		validQuery := buildDNSQuery(t, coverHost+".", dnsmessage.TypeA)

		// 2a) 生效中用户：POST 与 GET ?dns= 均正常 200 且返回 203.0.113.55
		doDoHPost := func(path string, body []byte) (int, []byte) {
			req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/dns-message")
			req.Header.Set("X-Real-IP", "198.51.100.61")
			w := httptest.NewRecorder()
			s.pub.ServeHTTP(w, req)
			return w.Code, w.Body.Bytes()
		}
		code, respBytes := doDoHPost(dohPath, validQuery)
		if code != http.StatusOK {
			t.Fatalf("live DoH POST got %d (%q), want 200", code, string(respBytes))
		}
		var p dnsmessage.Parser
		if _, err := p.Start(respBytes); err != nil {
			t.Fatalf("parse DoH response: %v", err)
		}
		if err := p.SkipAllQuestions(); err != nil {
			t.Fatal(err)
		}
		ans, err := p.Answer()
		if err != nil {
			t.Fatalf("expected DNS answer for cover host: %v", err)
		}
		aRec, ok := ans.Body.(*dnsmessage.AResource)
		if !ok || aRec.A != [4]byte{203, 0, 113, 55} {
			t.Fatalf("unexpected DNS A answer: %+v", ans.Body)
		}

		// GET ?dns=<base64url>
		b64 := base64.RawURLEncoding.EncodeToString(validQuery)
		reqGet := httptest.NewRequest(http.MethodGet, dohPath+"?dns="+b64, nil)
		reqGet.Header.Set("X-Real-IP", "198.51.100.61")
		wGet := httptest.NewRecorder()
		s.pub.ServeHTTP(wGet, reqGet)
		if wGet.Code != http.StatusOK {
			t.Fatalf("live DoH GET got %d, want 200", wGet.Code)
		}

		// 2b) 畸形与超大 DNS 报文：对有效 token 必须回 400（不 500、不 OOM）
		// 构造 QR=1 响应包和 2 个问题的异常包
		respFlagB := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 1, Response: true})
		respFlagPkt, _ := respFlagB.Finish()
		twoQB := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 2})
		_ = twoQB.StartQuestions()
		qn, _ := dnsmessage.NewName(coverHost + ".")
		_ = twoQB.Question(dnsmessage.Question{Name: qn, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
		_ = twoQB.Question(dnsmessage.Question{Name: qn, Type: dnsmessage.TypeAAAA, Class: dnsmessage.ClassINET})
		twoQPkt, _ := twoQB.Finish()

		badPayloads := []struct {
			name string
			body []byte
		}{
			{"empty", nil},
			{"truncated_3bytes", []byte{0x00, 0x01, 0x02}},
			{"qr_response_bit", respFlagPkt},
			{"two_questions", twoQPkt},
			{"oversized_513bytes", bytes.Repeat([]byte{0x41}, 513)},
			{"oversized_1MiB", bytes.Repeat([]byte{0x42}, 1<<20)},
		}
		for _, tc := range badPayloads {
			c, _ := doDoHPost(dohPath, tc.body)
			if c != http.StatusBadRequest {
				t.Fatalf("malformed/oversized DoH POST %s: got %d, want 400", tc.name, c)
			}
		}
		// GET 超长 ?dns= 与非法 base64 -> 400
		for _, q := range []string{"!!!not-base64!!!", strings.Repeat("A", 701), strings.Repeat("A", 4096)} {
			r := httptest.NewRequest(http.MethodGet, dohPath+"?dns="+q, nil)
			r.Header.Set("X-Real-IP", "198.51.100.61")
			w := httptest.NewRecorder()
			s.pub.ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("malformed/oversized DoH GET len=%d: got %d, want 400", len(q), w.Code)
			}
		}

		// 2c) 过期订阅（未关窗的 revivable 也不得通过 DoH 解析）-> 404
		s.exec(`UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '35 days', current_period_end = now() - interval '1 day' WHERE id = ?`, subID)
		if c, _ := doDoHPost(dohPath, validQuery); c != http.StatusNotFound {
			t.Fatalf("expired sub DoH got %d, want 404", c)
		}

		// 恢复订阅生效，再测封禁用户（users.status = 'suspended'）-> 404
		s.exec(`UPDATE subscriptions SET status = 'active', current_period_start = now() - interval '1 day', current_period_end = now() + interval '29 days' WHERE id = ?`, subID)
		s.exec(`UPDATE users SET status = 'suspended' WHERE id = ?`, uID)
		if c, _ := doDoHPost(dohPath, validQuery); c != http.StatusNotFound {
			t.Fatalf("suspended user DoH got %d, want 404", c)
		}

		// 恢复用户，停用订阅（admin terminate）-> 404
		s.exec(`UPDATE users SET status = 'active' WHERE id = ?`, uID)
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/subscriptions/"+subID.String()+"/terminate", `{"reason":"DoH停用测试"}`); st != http.StatusOK {
			t.Fatalf("terminate sub: %d %s", st, b)
		}
		if c, _ := doDoHPost(dohPath, validQuery); c != http.StatusNotFound {
			t.Fatalf("terminated sub DoH got %d, want 404", c)
		}

		// 2d) 站点级 DoH 密钥（pdk-...）：有效时 200，吊销后立即 404
		stKey, bKey := s.api(s.adm, admTok, http.MethodPost, "/v1/doh-keys", `{"label":"b3-key","limit_per_hour":1000}`)
		if stKey != http.StatusCreated && stKey != http.StatusOK {
			t.Fatalf("create doh key: %d %s", stKey, bKey)
		}
		keyResp := decode[struct {
			Key struct {
				ID string `json:"id"`
			} `json:"key"`
			Token string `json:"token"`
		}](t, bKey)
		keyPath := "/" + prefix + "/" + keyResp.Token + "/dns-query"
		if c, _ := doDoHPost(keyPath, validQuery); c != http.StatusOK {
			t.Fatalf("active site DoH key got %d, want 200", c)
		}
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/doh-keys/"+keyResp.Key.ID+"/revoke", `{"reason":"吊销测试"}`); st != http.StatusOK && st != http.StatusNoContent {
			t.Fatalf("revoke doh key: %d %s", st, b)
		}
		if c, _ := doDoHPost(keyPath, validQuery); c != http.StatusNotFound {
			t.Fatalf("revoked site DoH key got %d, want 404", c)
		}
	})

	// ---- 3) 防御中心（security）头部伪造不能误封无辜用户 ----
	t.Run("SecurityGuardIgnoresForgedXFFAndCFHeaders", func(t *testing.T) {
		planID, priceID := s.planWithServingNode(1000)
		_, uTok := s.userWithIP("203.0.113.50")
		_, outNo := s.buyAndPay(uTok, planID, priceID, epayCode)
		if st, b := s.epayCallback(epayCode, "TR-SEC-1", outNo, 1000); st != http.StatusOK {
			t.Fatalf("activate victim sub: %d %s", st, b)
		}
		var victimSub uuid.UUID
		s.scan(`SELECT id FROM subscriptions ORDER BY created_at DESC LIMIT 1`, nil, &victimSub)
		stRot, bRot := s.api(s.pub, uTok, http.MethodPost, "/v1/me/subscriptions/"+victimSub.String()+"/rotate", `{}`)
		if stRot != http.StatusOK {
			t.Fatalf("rotate victim sub: %d %s", stRot, bRot)
		}
		link := decode[struct {
			URL  string `json:"url"`
			Link string `json:"link"`
		}](t, bRot)
		rawLink := link.URL
		if rawLink == "" {
			rawLink = link.Link
		}
		parts := strings.Split(strings.TrimRight(rawLink, "/"), "/")
		prefix, victimTok := parts[len(parts)-2], parts[len(parts)-1]

		// 开启防御拦截模式与自动封禁（auto_ban_hits=5）；前置用例 TRUNCATE users CASCADE 会清空 guard_settings，故用 UPSERT 保底并在收尾恢复
		s.exec(`INSERT INTO guard_settings (id, mode, auto_ban, auto_ban_hits, auto_ban_minutes)
			VALUES (1, 'enforce', true, 5, 60)
			ON CONFLICT (id) DO UPDATE
			SET mode = EXCLUDED.mode, auto_ban = EXCLUDED.auto_ban, auto_ban_hits = EXCLUDED.auto_ban_hits, auto_ban_minutes = EXCLUDED.auto_ban_minutes`)
		t.Cleanup(func() {
			s.exec(`INSERT INTO guard_settings (id, mode, auto_ban)
				VALUES (1, 'monitor', false)
				ON CONFLICT (id) DO UPDATE SET mode = 'monitor', auto_ban = false`)
			_ = s.svc.security.Reload(context.Background())
		})
		if err := s.svc.security.Reload(context.Background()); err != nil {
			t.Fatalf("reload security: %v", err)
		}

		const victimIP = "203.0.113.50"
		const attackerIP = "198.51.100.200"

		// 攻击者发 12 次坏订阅请求，真实来源（nginx 覆写的 X-Real-IP）为 attackerIP，但伪造 X-Forwarded-For / CF-Connecting-IP 指向 victimIP
		for i := range 12 {
			badPath := fmt.Sprintf("/%s/nonexistent-token-guess-%02d", prefix, i)
			req := httptest.NewRequest(http.MethodGet, badPath, nil)
			req.RemoteAddr = "127.0.0.1:43210"
			req.Header.Set("X-Real-IP", attackerIP)
			req.Header.Set("X-Forwarded-For", victimIP)
			req.Header.Set("CF-Connecting-IP", victimIP)
			req.Header.Set("True-Client-IP", victimIP)
			req.Header.Set("User-Agent", "sqlmap/1.7")
			w := httptest.NewRecorder()
			s.pub.ServeHTTP(w, req)
		}
		// 也测缺少 X-Real-IP 时仅带伪造 X-Forwarded-For / CF-Connecting-IP，应回落到 RemoteAddr 而绝不取伪造头
		for i := range 8 {
			badPath := fmt.Sprintf("/%s/nonexistent-token-noxrip-%02d", prefix, i)
			req := httptest.NewRequest(http.MethodGet, badPath, nil)
			req.RemoteAddr = "198.51.100.201:43211"
			req.Header.Set("X-Forwarded-For", victimIP)
			req.Header.Set("CF-Connecting-IP", victimIP)
			req.Header.Set("User-Agent", "sqlmap/1.7")
			w := httptest.NewRecorder()
			s.pub.ServeHTTP(w, req)
		}

		// 核对 guard_events 和 guard_rules 中绝无 victimIP 被记为攻击者或被封
		if n := s.count(`SELECT count(*) FROM guard_rules WHERE value = ?`, victimIP); n != 0 {
			t.Fatalf("forged XFF/CF-Connecting-IP caused victim IP %s to be banned in guard_rules (%d rows)", victimIP, n)
		}
		if n := s.count(`SELECT count(*) FROM guard_events WHERE ip = ?`, victimIP); n != 0 {
			t.Fatalf("forged XFF/CF-Connecting-IP attributed %d guard_events to victim IP %s", n, victimIP)
		}

		// 受害者正常拉取订阅必须 200 成功
		reqVic := httptest.NewRequest(http.MethodGet, "/"+prefix+"/"+victimTok, nil)
		reqVic.Header.Set("X-Real-IP", victimIP)
		reqVic.Header.Set("User-Agent", "clash-verge/1.7.0")
		wVic := httptest.NewRecorder()
		s.pub.ServeHTTP(wVic, reqVic)
		if wVic.Code != http.StatusOK {
			t.Fatalf("innocent victim IP %s pull got %d, want 200", victimIP, wVic.Code)
		}
	})
}
