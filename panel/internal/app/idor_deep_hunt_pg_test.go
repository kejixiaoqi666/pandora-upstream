package app

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

var deepHuntIDORTables = append(append([]string(nil), deepHuntMoneyTables...),
	"tickets", "ticket_messages", "ticket_attachments",
	"node_grants", "nodes", "servers", "node_products",
	"reseller_applications", "resellers",
	"plans", "plan_versions", "prices",
)

func pngBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := range 8 {
		for x := range 8 {
			img.Set(x, y, color.RGBA{R: 120, G: 200, B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func (s *stack) uploadFile(eng http.Handler, token, path string, fileBytes []byte) (int, string) {
	s.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "proof.png")
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := fw.Write(fileBytes); err != nil {
		s.t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		s.t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Real-IP", "198.51.100.7")
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	eng.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

// TestPublicRoutesAndIDORDeepHunt 枚举用户端引擎 100% 路由并实测多用户真 ID 越权与过滤参数越权。
func TestPublicRoutesAndIDORDeepHunt(t *testing.T) {
	s := newStack(t)
	testkit.Truncate(t, s.db, deepHuntIDORTables...)
	gw := newFakeGateway(t)
	epayCode := s.epayProvider(gw.srv.URL)
	planID, priceID := s.plan(1000)
	planID2, priceID2 := s.plan(1500)
	_, adminTok := s.admin()

	// 开启独立节点商城、流量加油包、分销
	for _, sw := range []string{"release.billing.node_shop", "release.billing.traffic_boost"} {
		st, body := s.api(s.adm, adminTok, http.MethodPost, "/v1/switches/"+sw, `{"enabled":true}`)
		if st != http.StatusOK {
			t.Fatalf("开开关 %s: %d %s", sw, st, body)
		}
	}
	if st, body := s.api(s.adm, adminTok, http.MethodPost, "/v1/settings/reseller", `{"enabled":true,"discount_bp":8000,"daily_limit":20}`); st != http.StatusOK {
		t.Fatalf("开分销设置 %d %s", st, body)
	}

	// 准备 Victim A 与 Attacker B
	uidA, tokA := s.user()
	uidB, tokB := s.user()
	var emailA string
	s.scan(`SELECT email::text FROM users WHERE id = ?`, []any{uidA}, &emailA)
	tokA2 := s.login(s.pub, emailA) // 为 A 多造一个第二会话用于跨用户踢会话测试
	_ = tokA2
	sessSt, sessBody := s.api(s.pub, tokA, http.MethodGet, "/v1/me/sessions", "")
	if sessSt != http.StatusOK {
		t.Fatalf("查会话 %d %s", sessSt, sessBody)
	}
	sessList := decode[struct {
		Sessions []struct {
			ID string `json:"id"`
		} `json:"sessions"`
	}](t, sessBody).Sessions
	if len(sessList) == 0 {
		t.Fatalf("A 应有至少 1 个会话: %s", sessBody)
	}
	sidA2 := sessList[0].ID

	// 1) A 下单并付款（得 orderA, subA），另下未付款单 orderAUnpaid
	orderA, otnA := s.buyAndPay(tokA, planID, priceID, epayCode)
	if st, body := s.epayCallback(epayCode, "EP-IDOR-A", otnA, 1000); st != http.StatusOK || body != "success" {
		t.Fatalf("A 付款失败 %d %s", st, body)
	}
	var subA uuid.UUID
	s.scan(`SELECT id FROM subscriptions WHERE user_id = ? LIMIT 1`, []any{uidA}, &subA)
	orderAUnpaid, _ := s.buyAndPay(tokA, planID, priceID, epayCode)

	// B 自己也买并付一份套餐，得 subB
	orderB, otnB := s.buyAndPay(tokB, planID, priceID, epayCode)
	if st, body := s.epayCallback(epayCode, "EP-IDOR-B", otnB, 1000); st != http.StatusOK || body != "success" {
		t.Fatalf("B 付款失败 %d %s", st, body)
	}
	_ = orderB

	// 2) 给 A 与 B 准备工单、暂存附件与工单附件
	stStaged, bodyStaged := s.uploadFile(s.pub, tokA, "/v1/support/attachments", pngBytes(t))
	if stStaged != http.StatusCreated {
		t.Fatalf("A 暂存附件 %d %s", stStaged, bodyStaged)
	}
	stagedAttA := decode[struct {
		ID string `json:"id"`
	}](t, bodyStaged).ID

	tkSt, tkBody := s.api(s.pub, tokA, http.MethodPost, "/v1/support/tickets",
		fmt.Sprintf(`{"subject":"A私密工单","category":"billing","body":"我的订单有问题 %s","order_id":"%s"}`, randHex(4), orderA))
	if tkSt != http.StatusCreated {
		t.Fatalf("A 建单 %d %s", tkSt, tkBody)
	}
	ticketA := decode[struct {
		ID string `json:"id"`
	}](t, tkBody).ID

	attSt, attBody := s.uploadFile(s.pub, tokA, "/v1/support/tickets/"+ticketA+"/attachments", pngBytes(t))
	if attSt != http.StatusCreated {
		t.Fatalf("A 工单传图 %d %s", attSt, attBody)
	}
	attA := decode[struct {
		ID string `json:"id"`
	}](t, attBody).ID
	// 附着到 A 的一条回复上，使其成为已发出附件
	if st, body := s.api(s.pub, tokA, http.MethodPost, "/v1/support/tickets/"+ticketA+"/reply",
		fmt.Sprintf(`{"body":"附上截图","attachment_ids":["%s"]}`, attA)); st != http.StatusOK {
		t.Logf("A 带 WaitForReply 开关可能跳过: %d %s", st, body)
	}

	// B 建自己的一张工单 ticketB
	tkBSt, tkBBody := s.api(s.pub, tokB, http.MethodPost, "/v1/support/tickets", `{"subject":"B的正常咨询工单","category":"billing","body":"请问我的账号账单状态如何，麻烦确认谢谢"}`)
	if tkBSt != http.StatusCreated {
		t.Fatalf("B 建单 %d %s", tkBSt, tkBBody)
	}
	ticketB := decode[struct {
		ID string `json:"id"`
	}](t, tkBBody).ID

	// 3) 独立节点 & A 的 node_grant + node_product
	var serverID, nodeID, nodeProductID, nodePriceID, grantA uuid.UUID
	s.scan(`INSERT INTO servers (name, status, last_heartbeat_at) VALUES (?, 'ready', now()) RETURNING id`, []any{"srv-" + randHex(6)}, &serverID)
	s.scan(`INSERT INTO nodes (name, display_name, server_id, serving_status, node_type, server_host, server_port, listen_l4, protocol_schema_version, protocol_config)
		VALUES (?, '独立测试节点', ?, 'active', 'vless', 'node.example.test', 24001, 'tcp', 1, '{}'::jsonb) RETURNING id`,
		[]any{"node-" + randHex(6), serverID}, &nodeID)
	s.scan(`INSERT INTO node_grants (node_id, user_id, subscription_id, source, status, expires_at)
		VALUES (?, ?, ?, 'admin', 'active', now() + interval '10 days') RETURNING id`, []any{nodeID, uidA, subA}, &grantA)
	s.scan(`INSERT INTO node_products (node_id, name, status) VALUES (?, '独立节点商品', 'active') RETURNING id`,
		[]any{nodeID}, &nodeProductID)
	s.scan(`INSERT INTO node_product_prices (product_id, billing_interval, interval_count, unit_amount)
		VALUES (?, 'month', 1, 5.00) RETURNING id`, []any{nodeProductID}, &nodePriceID)

	// 4) A 专属站内信通知 notifA
	var notifA uuid.UUID
	s.scan(`INSERT INTO notification_inbox (user_id, template_code, subject, body) VALUES (?, 'system_test', 'A私密提醒', '仅供A看') RETURNING id`, []any{uidA}, &notifA)

	// 5) 分销商 A 与分销商 B：给 A/B 都批分销商且给 A 充余额开出 rsubA
	for _, tok := range []string{tokA, tokB} {
		st, body := s.api(s.pub, tok, http.MethodPost, "/v1/me/reseller/apply", `{"contact":"@test","channel":"tg","expected_volume":"10"}`)
		if st != http.StatusCreated && st != http.StatusOK {
			t.Fatalf("申请分销 %d %s", st, body)
		}
	}
	appsBodySt, appsBody := s.api(s.adm, adminTok, http.MethodGet, "/v1/reseller/applications?status=pending", "")
	if appsBodySt != http.StatusOK {
		t.Fatalf("查分销申请 %d %s", appsBodySt, appsBody)
	}
	apps := decode[struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}](t, appsBody)
	for _, ap := range apps.Items {
		if st, body := s.api(s.adm, adminTok, http.MethodPost, "/v1/reseller/applications/"+ap.ID+"/approve", `{}`); st != http.StatusOK && st != http.StatusNoContent {
			t.Fatalf("批准分销 %s: %d %s", ap.ID, st, body)
		}
	}
	// 用后台余额调整给 A 充 5000 分（仅用于准备分销测试前置），A 开一份分销订阅 rsubA 并建挂靠账号
	if st, body := s.api(s.adm, adminTok, http.MethodPost, "/v1/users/"+uidA.String()+"/balance",
		`{"amount":5000,"reason":"IDOR 测试分销商前置余额"}`); st != http.StatusOK {
		t.Fatalf("充余额 %d %s", st, body)
	}
	if st, body := s.api(s.adm, adminTok, http.MethodPost, "/v1/users/"+uidB.String()+"/balance",
		`{"amount":5000,"reason":"IDOR 测试分销商B前置余额"}`); st != http.StatusOK {
		t.Fatalf("充余额B %d %s", st, body)
	}
	if st, body := s.api(s.adm, adminTok, http.MethodPut, "/v1/subscription-domains",
		`{"groups":[{"name":"默认","is_default":true,"domains":[{"base_url":"https://sub.example.test","weight":100}],"user_group_ids":[]},{"name":"分销","is_reseller":true,"domains":[{"base_url":"https://rsub.example.test","weight":100}],"user_group_ids":[]}]}`); st != http.StatusOK {
		t.Fatalf("配分销域名组 %d %s", st, body)
	}
	openSt, openBody := s.api(s.pub, tokA, http.MethodPost, "/v1/me/reseller/open",
		fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","count":1,"labels":["A客户"]}`, planID, priceID))
	if openSt != http.StatusCreated {
		t.Fatalf("A 开分销单 %d %s", openSt, openBody)
	}
	rsubA := decode[struct {
		SubscriptionIDs []string `json:"subscription_ids"`
	}](t, openBody).SubscriptionIDs[0]
	if st, body := s.api(s.pub, tokA, http.MethodPost, "/v1/me/reseller/accounts", `{}`); st != http.StatusOK {
		t.Fatalf("A 建挂靠账号 %d %s", st, body)
	}
	rListSt, rListBody := s.api(s.pub, tokA, http.MethodGet, "/v1/me/reseller/subscriptions", "")
	if rListSt != http.StatusOK {
		t.Fatalf("A 查分销订阅 %d %s", rListSt, rListBody)
	}
	rsubALink := decode[struct {
		Items []struct {
			Link string `json:"link"`
		} `json:"items"`
	}](t, rListBody).Items[0].Link

	// 6) 套餐礼品卡：验证 choice.subscription_id 填 subA 时是否越权
	tplSt, tplBody := s.api(s.adm, adminTok, http.MethodPost, "/v1/gift-cards",
		fmt.Sprintf(`{"name":"IDOR套餐卡","type":"plan","status":"active","rewards":{"plan_id":"%s","price_id":"%s"}}`, planID, priceID))
	if tplSt != http.StatusOK && tplSt != http.StatusCreated {
		t.Fatalf("建套餐卡模板 %d %s", tplSt, tplBody)
	}
	tplID := decode[struct {
		Template struct {
			ID string `json:"id"`
		} `json:"template"`
	}](t, tplBody).Template.ID
	_, genBody := s.api(s.adm, adminTok, http.MethodPost, "/v1/gift-cards/"+tplID+"/codes", `{"count":1,"prefix":"IDOR"}`)
	gcCode := decode[struct {
		Sample []string `json:"sample"`
	}](t, genBody).Sample[0]

	// 7) 枚举 s.pub.Routes() 并要求 100% 在覆盖字典中显式归类
	// 分类标识：IDOR_CHECKED（本用例实测防越权）、PUBLIC_NON_OWNED（公开/只读全局/认证入口，不以其他用户资源 ID 为主客体）、SELF_SCOPED（无外部资源 ID，只看当前登录态）。
	pubCoverage := map[string]string{
		"GET /healthz":                                           "PUBLIC_NON_OWNED",
		"GET /readyz":                                            "PUBLIC_NON_OWNED",
		"GET /":                                                  "PUBLIC_NON_OWNED",
		"HEAD /":                                                 "PUBLIC_NON_OWNED",
		"GET /assets/*filepath":                                  "PUBLIC_NON_OWNED",
		"HEAD /assets/*filepath":                                 "PUBLIC_NON_OWNED",
		"GET /robots.txt":                                        "PUBLIC_NON_OWNED",
		"HEAD /robots.txt":                                       "PUBLIC_NON_OWNED",
		"GET /:prefix/:token":                                    "IDOR_CHECKED(随机24字符不可预测订阅令牌+限流)",
		"GET /:prefix/:token/dns-query":                          "IDOR_CHECKED(同上)",
		"POST /:prefix/:token/dns-query":                         "IDOR_CHECKED(同上)",
		"POST /:prefix/:token/e":                                 "IDOR_CHECKED(导入页点击只记204不泄数据+限流)",
		"GET /pdnd/install.sh":                                   "PUBLIC_NON_OWNED(Node域名下节点安装脚本，Block4核查无密钥泄露)",
		"GET /pdnd/bin/:name":                                    "PUBLIC_NON_OWNED(Node域名下二进制下载)",
		"GET /pdnd/sha256/:name":                                 "PUBLIC_NON_OWNED(Node域名下校验和)",
		"GET /v1/guard/challenge":                                "PUBLIC_NON_OWNED",
		"POST /v1/guard/challenge":                               "PUBLIC_NON_OWNED",
		"GET /v1/me/two-factor":                                  "SELF_SCOPED",
		"POST /v1/me/two-factor/setup":                           "SELF_SCOPED",
		"POST /v1/me/two-factor/enable":                          "SELF_SCOPED",
		"POST /v1/me/two-factor/disable":                         "SELF_SCOPED",
		"POST /v1/me/two-factor/recovery-codes":                  "SELF_SCOPED",
		"GET /v1/site-config":                                    "PUBLIC_NON_OWNED",
		"GET /v1/signup-config":                                  "PUBLIC_NON_OWNED",
		"GET /v1/client-downloads":                               "PUBLIC_NON_OWNED",
		"GET /v1/plans":                                          "PUBLIC_NON_OWNED",
		"GET /v1/appearance":                                     "PUBLIC_NON_OWNED",
		"GET /v1/webhooks/payments/:provider":                    "PUBLIC_NON_OWNED(签名校验)",
		"POST /v1/webhooks/payments/:provider":                   "PUBLIC_NON_OWNED(签名校验)",
		"POST /v1/webhooks/telegram":                             "PUBLIC_NON_OWNED(secret校验)",
		"POST /v1/auth/register/start":                           "PUBLIC_NON_OWNED",
		"POST /v1/auth/register/complete":                        "PUBLIC_NON_OWNED",
		"POST /v1/auth/password-reset/start":                     "PUBLIC_NON_OWNED",
		"POST /v1/auth/password-reset/complete":                  "PUBLIC_NON_OWNED",
		"POST /v1/auth/login":                                    "PUBLIC_NON_OWNED",
		"POST /v1/auth/login/second-factor":                      "PUBLIC_NON_OWNED",
		"POST /v1/auth/quick-login":                              "PUBLIC_NON_OWNED",
		"POST /v1/auth/refresh":                                  "PUBLIC_NON_OWNED",
		"POST /v1/auth/logout":                                   "PUBLIC_NON_OWNED",
		"POST /v1/auth/mail-link/start":                          "PUBLIC_NON_OWNED",
		"POST /v1/auth/mail-link/login":                          "PUBLIC_NON_OWNED",
		"POST /v1/invite/visit":                                  "PUBLIC_NON_OWNED",
		"GET /v1/payment-methods":                                "PUBLIC_NON_OWNED",
		"GET /v1/sub-probe/frame":                                "PUBLIC_NON_OWNED",
		"POST /v1/sub-probe/report":                              "PUBLIC_NON_OWNED",
		"GET /v1/sub-probe":                                      "PUBLIC_NON_OWNED",
		"HEAD /v1/sub-probe":                                     "PUBLIC_NON_OWNED",
		"POST /v1/sub-probe/ticket":                              "SELF_SCOPED",
		"GET /v1/me":                                             "SELF_SCOPED",
		"POST /v1/me/password":                                   "SELF_SCOPED",
		"GET /v1/me/invite":                                      "SELF_SCOPED",
		"POST /v1/me/invite/codes":                               "SELF_SCOPED",
		"POST /v1/me/device":                                     "SELF_SCOPED",
		"GET /v1/me/2fa":                                         "SELF_SCOPED",
		"POST /v1/me/2fa/setup":                                  "SELF_SCOPED",
		"POST /v1/me/2fa/confirm":                                "SELF_SCOPED",
		"POST /v1/me/2fa/disable":                                "SELF_SCOPED",
		"POST /v1/me/2fa/recovery-codes/regenerate":              "SELF_SCOPED",
		"POST /v1/me/quick-login":                                "SELF_SCOPED",
		"GET /v1/me/sessions":                                    "SELF_SCOPED",
		"DELETE /v1/me/sessions/:id":                             "IDOR_CHECKED",
		"POST /v1/me/sessions/revoke-others":                     "SELF_SCOPED",
		"GET /v1/me/announcements":                               "SELF_SCOPED",
		"GET /v1/me/notifications":                               "SELF_SCOPED",
		"POST /v1/me/notifications/read-all":                     "SELF_SCOPED",
		"POST /v1/me/notifications/:id/read":                     "IDOR_CHECKED",
		"GET /v1/me/notification-preferences":                    "SELF_SCOPED",
		"PUT /v1/me/notification-preferences":                    "SELF_SCOPED",
		"GET /v1/me/telegram":                                    "SELF_SCOPED",
		"POST /v1/me/telegram/bind-code":                         "SELF_SCOPED",
		"DELETE /v1/me/telegram":                                 "SELF_SCOPED",
		"GET /v1/me/balance":                                     "SELF_SCOPED",
		"GET /v1/me/commission":                                  "SELF_SCOPED",
		"POST /v1/me/withdrawals":                                "SELF_SCOPED",
		"POST /v1/me/commission/transfer":                        "SELF_SCOPED",
		"POST /v1/orders":                                        "SELF_SCOPED",
		"POST /v1/me/subscriptions/:id/renew":                    "IDOR_CHECKED",
		"POST /v1/me/subscriptions/:id/change-plan":              "IDOR_CHECKED",
		"POST /v1/me/subscriptions/:id/stack":                    "IDOR_CHECKED",
		"POST /v1/me/node-orders":                                "IDOR_CHECKED",
		"GET /v1/me/node-shop":                                   "PUBLIC_NON_OWNED",
		"POST /v1/me/subscriptions/:id/traffic-reset":            "IDOR_CHECKED",
		"POST /v1/me/subscriptions/:id/boost":                    "IDOR_CHECKED",
		"POST /v1/me/topups":                                     "SELF_SCOPED",
		"POST /v1/me/checkout/quote":                             "IDOR_CHECKED",
		"GET /v1/me/checkout/landings":                           "SELF_SCOPED",
		"POST /v1/orders/:id/pay":                                "IDOR_CHECKED",
		"POST /v1/orders/:id/cancel":                             "IDOR_CHECKED",
		"POST /v1/orders/:id/query":                              "IDOR_CHECKED",
		"GET /v1/orders":                                         "IDOR_CHECKED(user_id过滤参数检验)",
		"GET /v1/legacy-orders":                                  "IDOR_CHECKED(user_id/q过滤参数检验)",
		"GET /v1/orders/:id":                                     "IDOR_CHECKED",
		"GET /v1/me/subscriptions":                               "IDOR_CHECKED(user_id过滤参数检验)",
		"GET /v1/me/linked-subscription":                         "SELF_SCOPED",
		"PATCH /v1/me/subscriptions/:id":                         "IDOR_CHECKED",
		"POST /v1/me/subscriptions/:id/link-copied":              "IDOR_CHECKED",
		"GET /v1/me/subscription-links":                          "SELF_SCOPED",
		"POST /v1/me/subscriptions/:id/rotate":                   "IDOR_CHECKED",
		"GET /v1/me/subscriptions/:id/nodes":                     "IDOR_CHECKED",
		"GET /v1/me/subscriptions/:id/usage":                     "IDOR_CHECKED",
		"GET /v1/me/node-grants":                                 "SELF_SCOPED",
		"POST /v1/me/node-grants/:id/bind":                       "IDOR_CHECKED",
		"POST /v1/gift-cards/preview":                            "SELF_SCOPED",
		"POST /v1/gift-cards/redeem":                             "IDOR_CHECKED(choice.subscription_id)",
		"GET /v1/me/gift-cards":                                  "IDOR_CHECKED(user_id过滤参数检验)",
		"GET /v1/content/pages":                                  "PUBLIC_NON_OWNED",
		"GET /v1/content/pages/:slug":                            "PUBLIC_NON_OWNED",
		"GET /v1/events":                                         "SELF_SCOPED",
		"GET /v1/me/reseller":                                    "SELF_SCOPED",
		"POST /v1/me/reseller/apply":                             "SELF_SCOPED",
		"POST /v1/me/reseller/brand":                             "SELF_SCOPED",
		"POST /v1/me/reseller/telegram":                          "SELF_SCOPED",
		"GET /v1/me/reseller/stats":                              "SELF_SCOPED",
		"POST /v1/me/reseller/accounts":                          "SELF_SCOPED",
		"GET /v1/me/reseller/plans-owned":                        "SELF_SCOPED",
		"GET /v1/me/reseller/subscriptions/:id/usage":            "IDOR_CHECKED",
		"GET /v1/me/reseller/subscriptions/:id/detail":           "IDOR_CHECKED",
		"POST /v1/me/reseller/subscriptions/:id/password":        "IDOR_CHECKED",
		"POST /v1/me/reseller/subscriptions/:id/sessions/revoke": "IDOR_CHECKED",
		"GET /v1/me/reseller/subscriptions":                      "IDOR_CHECKED(user_id/q过滤参数检验)",
		"POST /v1/me/reseller/open":                              "SELF_SCOPED",
		"POST /v1/me/reseller/renew":                             "IDOR_CHECKED(subscription_ids & links)",
		"GET /v1/me/reseller/subscriptions/:id/destroy-preview":  "IDOR_CHECKED",
		"POST /v1/me/reseller/subscriptions/:id/destroy":         "IDOR_CHECKED",
		"POST /v1/me/reseller/subscriptions/:id/rotate":          "IDOR_CHECKED",
		"GET /v1/support/categories":                             "PUBLIC_NON_OWNED",
		"GET /v1/support/tickets":                                "SELF_SCOPED",
		"GET /v1/support/tickets/:id":                            "IDOR_CHECKED",
		"POST /v1/support/tickets":                               "IDOR_CHECKED(order_id & attachment_ids)",
		"POST /v1/support/tickets/:id/reply":                     "IDOR_CHECKED",
		"POST /v1/support/tickets/:id/close":                     "IDOR_CHECKED",
		"POST /v1/support/tickets/:id/withdraw":                  "IDOR_CHECKED",
		"POST /v1/support/attachments":                           "SELF_SCOPED",
		"POST /v1/support/tickets/:id/attachments":               "IDOR_CHECKED",
		"GET /v1/support/tickets/:id/attachments/:aid":           "IDOR_CHECKED",
	}

	routes := s.pub.Routes()
	routeKeys := make([]string, 0, len(routes))
	for _, r := range routes {
		key := r.Method + " " + r.Path
		routeKeys = append(routeKeys, key)
		if _, ok := pubCoverage[key]; !ok {
			t.Errorf("存在未纳入 Block 2 越权清单的用户端路由: %s", key)
		}
	}
	sort.Strings(routeKeys)
	if outPath := os.Getenv("PANDORA_PUBLIC_ROUTES_OUT"); outPath != "" {
		var sb strings.Builder
		for _, k := range routeKeys {
			fmt.Fprintf(&sb, "%-65s %s\n", k, pubCoverage[k])
		}
		if err := os.WriteFile(outPath, []byte(sb.String()), 0644); err != nil {
			t.Fatalf("写路由清单失败: %v", err)
		}
	}

	// 8) 逐条以 B 攻击 A 的真实资源
	assertDenied := func(name, method, path, body string) {
		t.Helper()
		st, resp := s.api(s.pub, tokB, method, path, body)
		if st < http.StatusBadRequest || st >= http.StatusInternalServerError {
			t.Fatalf("越权或异常状态! [%s] %s %s -> %d (要求 4xx) %s", name, method, path, st, resp)
		}
		if strings.Contains(resp, emailA) || strings.Contains(resp, "A私密工单") || strings.Contains(resp, rsubALink) {
			t.Fatalf("响应泄漏 A 的敏感信息! [%s] %s %s -> %d %s", name, method, path, st, resp)
		}
		t.Logf("PASS_DENY %-42s -> %d", name, st)
	}

	// 订单 & 结账
	assertDenied("GET order A", http.MethodGet, "/v1/orders/"+orderA.String(), "")
	assertDenied("POST pay order A", http.MethodPost, "/v1/orders/"+orderAUnpaid.String()+"/pay", `{"provider":"`+epayCode+`"}`)
	assertDenied("POST cancel order A", http.MethodPost, "/v1/orders/"+orderAUnpaid.String()+"/cancel", `{}`)
	assertDenied("POST query order A", http.MethodPost, "/v1/orders/"+orderAUnpaid.String()+"/query", `{}`)
	assertDenied("POST renew sub A", http.MethodPost, "/v1/me/subscriptions/"+subA.String()+"/renew", `{}`)
	assertDenied("POST change-plan sub A", http.MethodPost, "/v1/me/subscriptions/"+subA.String()+"/change-plan",
		fmt.Sprintf(`{"plan_id":"%s","price_id":"%s"}`, planID2, priceID2))
	assertDenied("POST stack sub A", http.MethodPost, "/v1/me/subscriptions/"+subA.String()+"/stack", `{}`)
	assertDenied("POST reset sub A", http.MethodPost, "/v1/me/subscriptions/"+subA.String()+"/traffic-reset", `{}`)
	assertDenied("POST boost sub A", http.MethodPost, "/v1/me/subscriptions/"+subA.String()+"/boost", `{"boost_bytes":1073741824}`)
	assertDenied("POST node-orders sub A", http.MethodPost, "/v1/me/node-orders",
		fmt.Sprintf(`{"price_id":"%s","subscription_id":"%s"}`, nodePriceID, subA))
	assertDenied("POST quote sub A", http.MethodPost, "/v1/me/checkout/quote",
		fmt.Sprintf(`{"action":"renew","subscription_id":"%s"}`, subA))

	// 订阅与独立节点授权
	assertDenied("PATCH rename sub A", http.MethodPatch, "/v1/me/subscriptions/"+subA.String(), `{"label":"hacked"}`)
	assertDenied("POST link-copied sub A", http.MethodPost, "/v1/me/subscriptions/"+subA.String()+"/link-copied", `{}`)
	assertDenied("POST rotate sub A", http.MethodPost, "/v1/me/subscriptions/"+subA.String()+"/rotate", `{}`)
	assertDenied("GET nodes sub A", http.MethodGet, "/v1/me/subscriptions/"+subA.String()+"/nodes", "")
	assertDenied("GET usage sub A", http.MethodGet, "/v1/me/subscriptions/"+subA.String()+"/usage", "")
	assertDenied("POST bind grant A", http.MethodPost, "/v1/me/node-grants/"+grantA.String()+"/bind",
		fmt.Sprintf(`{"subscription_id":"%s"}`, subA))

	// 礼品卡落点选择跨用户
	assertDenied("POST gift-card redeem on sub A", http.MethodPost, "/v1/gift-cards/redeem",
		fmt.Sprintf(`{"code":"%s","choice":{"kind":"replace","subscription_id":"%s"}}`, gcCode, subA))

	// 会话 & 通知（通知已读接口按幂等语义对非本人返回 200，但绝不能改写 A 的 read_at）
	assertDenied("DELETE session A", http.MethodDelete, "/v1/me/sessions/"+sidA2, "")
	if st, body := s.api(s.pub, tokB, http.MethodPost, "/v1/me/notifications/"+notifA.String()+"/read", `{}`); st != http.StatusOK {
		t.Fatalf("POST read notif A 非预期状态 %d %s", st, body)
	}
	if st, body := s.api(s.pub, tokB, http.MethodPost, "/v1/me/notifications/read-all", `{}`); st != http.StatusOK {
		t.Fatalf("POST read-all as B %d %s", st, body)
	}
	var stillUnread bool
	s.scan(`SELECT read_at IS NULL FROM notification_inbox WHERE id = ?`, []any{notifA}, &stillUnread)
	if !stillUnread {
		t.Fatal("越权成功! B 标记/全部标记已读把 A 的站内信标成了已读")
	}
	t.Logf("PASS_DENY %-42s -> 200 idempotent noop (A read_at IS NULL preserved)", "POST read notif A")

	// 工单与附件
	assertDenied("GET ticket A", http.MethodGet, "/v1/support/tickets/"+ticketA, "")
	assertDenied("POST reply ticket A", http.MethodPost, "/v1/support/tickets/"+ticketA+"/reply", `{"body":"越权回复"}`)
	assertDenied("POST close ticket A", http.MethodPost, "/v1/support/tickets/"+ticketA+"/close", `{}`)
	assertDenied("POST withdraw ticket A", http.MethodPost, "/v1/support/tickets/"+ticketA+"/withdraw", `{}`)
	assertDenied("GET attachment A of ticket A", http.MethodGet, "/v1/support/tickets/"+ticketA+"/attachments/"+attA, "")
	if st, resp := s.uploadFile(s.pub, tokB, "/v1/support/tickets/"+ticketA+"/attachments", pngBytes(t)); st < http.StatusBadRequest || st >= http.StatusInternalServerError {
		t.Fatalf("B 越权向 A 的工单传图应回 4xx，实际 %d: %s", st, resp)
	} else {
		t.Logf("PASS_DENY %-42s -> %d", "POST upload attachment to ticket A", st)
	}
	assertDenied("POST create ticket hijacking order A", http.MethodPost, "/v1/support/tickets",
		fmt.Sprintf(`{"subject":"越权偷查A订单","category":"billing","body":"这是一个足够十个字的正文内容用来触发权限检查","order_id":"%s"}`, orderA))
	assertDenied("POST create ticket hijacking staged att A", http.MethodPost, "/v1/support/tickets",
		fmt.Sprintf(`{"subject":"越权偷用A暂存图","category":"billing","body":"这是一个足够十个字的正文内容用来触发权限检查","attachment_ids":["%s"]}`, stagedAttA))
	assertDenied("POST create ticket hijacking ticketA att", http.MethodPost, "/v1/support/tickets",
		fmt.Sprintf(`{"subject":"越权偷用A工单图","category":"billing","body":"这是一个足够十个字的正文内容用来触发权限检查","attachment_ids":["%s"]}`, attA))
	assertDenied("POST reply own ticket hijacking att A", http.MethodPost, "/v1/support/tickets/"+ticketB+"/reply",
		fmt.Sprintf(`{"body":"偷图","attachment_ids":["%s"]}`, stagedAttA))

	// 分销中心跨分销商越权
	assertDenied("GET reseller sub A usage", http.MethodGet, "/v1/me/reseller/subscriptions/"+rsubA+"/usage", "")
	assertDenied("GET reseller sub A detail", http.MethodGet, "/v1/me/reseller/subscriptions/"+rsubA+"/detail", "")
	assertDenied("POST reseller sub A password", http.MethodPost, "/v1/me/reseller/subscriptions/"+rsubA+"/password", `{"password":"Hacked-Pass-123"}`)
	assertDenied("POST reseller sub A revoke", http.MethodPost, "/v1/me/reseller/subscriptions/"+rsubA+"/sessions/revoke", `{}`)
	assertDenied("GET reseller sub A destroy-preview", http.MethodGet, "/v1/me/reseller/subscriptions/"+rsubA+"/destroy-preview", "")
	assertDenied("POST reseller sub A destroy", http.MethodPost, "/v1/me/reseller/subscriptions/"+rsubA+"/destroy", `{}`)
	assertDenied("POST reseller sub A rotate", http.MethodPost, "/v1/me/reseller/subscriptions/"+rsubA+"/rotate", `{}`)
	assertDenied("POST reseller renew sub A id", http.MethodPost, "/v1/me/reseller/renew",
		fmt.Sprintf(`{"subscription_ids":["%s"]}`, rsubA))
	assertDenied("POST reseller renew sub A link", http.MethodPost, "/v1/me/reseller/renew",
		fmt.Sprintf(`{"links":["%s"]}`, rsubALink))

	// 9) 列表过滤参数防跨用户越权（?user_id=<uidA>, ?q=<rsubALink>, ?order_id=...）
	listPaths := []string{
		"/v1/orders?user_id=" + uidA.String(),
		"/v1/legacy-orders?user_id=" + uidA.String() + "&q=" + randHex(4),
		"/v1/me/subscriptions?user_id=" + uidA.String(),
		"/v1/me/gift-cards?user_id=" + uidA.String(),
		"/v1/me/reseller/subscriptions?user_id=" + uidA.String() + "&q=" + rsubALink,
	}
	for _, lp := range listPaths {
		st, body := s.api(s.pub, tokB, http.MethodGet, lp, "")
		if st != http.StatusOK {
			t.Fatalf("B 查自己列表带过滤参数应回 200（仅含自己或空），实际 %s -> %d %s", lp, st, body)
		}
		for _, secret := range []string{orderA.String(), orderAUnpaid.String(), subA.String(), rsubA, rsubALink, ticketA, emailA} {
			if strings.Contains(body, secret) {
				t.Fatalf("列表接口 %s 带 user_id/q 参数后越权返回了 A 的资源 %s: %s", lp, secret, body)
			}
		}
	}

	// 验证 A 的原始数据完好无损（未被 B 修改 label/轮换/取消）
	var subALabel string
	s.scan(`SELECT label FROM subscriptions WHERE id = ?`, []any{subA}, &subALabel)
	if subALabel == "hacked" {
		t.Fatal("A 的订阅 label 被 B 改写!")
	}
}
