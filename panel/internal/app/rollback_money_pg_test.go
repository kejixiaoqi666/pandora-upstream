package app

// 钱的六条路径跨版本接手（回滚兼容检查 .github/scripts/rollback-compat.sh 的一段）：新版（本进程的真栈）开头，
// 上一生产实际程序（candidate）接着办同一笔业务，再升回新版（again）把这笔办完或重试，每段都核对库里的事实与接口。
// 夹具与真实路径用例（money_paths_*）共用：假易支付网关、真签名回调、真登录令牌；两个 serve 子进程与本栈共用库和 miniredis。
// 只用虚构数据；不打印子进程的日志、请求或响应（含令牌与订阅链接）。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

// rbClient 在一个 serve 子进程上发请求；状态码不对只报路径的最后一段与状态码。
type rbClient struct {
	t  *testing.T
	do func(admin bool, method, path, body string, hdr map[string]string) (int, []byte)
}

func (c rbClient) call(admin bool, tok, method, path, body string, want int) []byte {
	c.t.Helper()
	st, data := c.do(admin, method, path, body, map[string]string{"Authorization": "Bearer " + tok})
	if st != want {
		c.t.Errorf("%s %s HTTP %d，期望 %d", method, lastSeg(path), st, want)
	}
	return data
}

// callback 推一笔签好名的易支付成功回调，渠道要拿到 success。
func (c rbClient) callback(code, tradeNo, outTradeNo string, cents int64) {
	c.t.Helper()
	st, data := c.do(false, http.MethodGet, epayCallbackPath(code, tradeNo, outTradeNo, cents), "", nil)
	if st != http.StatusOK || string(data) != "success" {
		c.t.Errorf("回调 %s HTTP %d", tradeNo, st)
	}
}

func (c rbClient) balance(tok string) int64 {
	c.t.Helper()
	var b struct{ Balance int64 }
	if json.Unmarshal(c.call(false, tok, http.MethodGet, "/v1/me/balance", "", http.StatusOK), &b) != nil {
		c.t.Error("钱包响应不是 JSON")
	}
	return b.Balance
}

// pull 用客户端的 UA 在订阅域名上拉一次订阅链接，回状态码。
func (c rbClient) pull(link string) int {
	c.t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		c.t.Fatal("订阅链接不是合法地址")
	}
	st, _ := c.do(false, http.MethodGet, u.Path, "", map[string]string{"Host": "sub.example.test", "User-Agent": "clash-verge/v2.0.0"})
	return st
}

func lastSeg(p string) string {
	p, _, _ = strings.Cut(p, "?")
	return p[strings.LastIndex(p, "/")+1:]
}

// rbMoney 是六组共用的前置：假易支付渠道、带在线节点的 10 元月付套餐、管理员、订阅域名、打开单买节点。
type rbMoney struct {
	*stack
	gw              *fakeGateway
	code, adminTok  string
	planID, priceID uuid.UUID
}

// rbGroup 是一组跨版本业务：seed 在新版造数，steps[0] 是上一生产程序接手，steps[1] 是再升新版。
type rbGroup struct {
	name  string
	seed  func()
	steps [2]func(c rbClient)
}

// TestRollbackMoneyPaths 只由 rollback-compat 运行（另见 TestRollbackGiftCards）。
func TestRollbackMoneyPaths(t *testing.T) {
	current, candidate, dsn := rollbackBins(t)
	s := newStack(t)
	m := &rbMoney{stack: s, gw: newFakeGateway(t)}
	m.code = s.epayProvider(m.gw.srv.URL)
	m.planID, m.priceID = s.planWithServingNode(1000)
	_, m.adminTok = s.admin()
	s.enableSwitch(m.adminTok, settingssvc.SwitchReleaseNodeShop)
	if st, b := s.api(s.adm, m.adminTok, http.MethodPut, "/v1/subscription-domains",
		`{"groups":[{"name":"默认","is_default":true,"domains":[{"base_url":"https://sub.example.test","weight":100}],"user_group_ids":[]}]}`); st != http.StatusOK {
		t.Fatalf("订阅域名 %d %s", st, b)
	}
	// 换链组放最后：它在再升前把共用 Redis 的时钟拨快 11 分钟
	groups := []rbGroup{m.paidOnce(), m.balancePay(), m.latePay(), m.suspenseRefund(), m.nodeRefund(), m.linkRotate()}
	for _, g := range groups {
		g.seed()
	}
	s.assertLedgerBalanced()
	rollbackDB(t, s, dsn)
	for i, phase := range []struct{ name, bin string }{{"candidate", candidate}, {"again", current}} {
		t.Run(phase.name, func(t *testing.T) {
			c := rbClient{t: t, do: rollbackServe(t, phase.bin)}
			for _, g := range groups {
				t.Run(g.name, func(t *testing.T) {
					s.t, c.t = t, t
					defer func(parent *testing.T) { s.t = parent }(s.t)
					g.steps[i](c)
					s.assertLedgerBalanced()
				})
			}
		})
	}
}

// credit 后台给用户加余额（分）。
func (m *rbMoney) credit(uid uuid.UUID, cents int64) {
	m.t.Helper()
	if st, b := m.api(m.adm, m.adminTok, http.MethodPost, "/v1/users/"+uid.String()+"/balance",
		fmt.Sprintf(`{"amount":%d,"reason":"跨版本验证充值"}`, cents)); st != http.StatusOK && st != http.StatusCreated {
		m.t.Fatalf("加余额 %d %s", st, b)
	}
}

// orderBody 是新开一份 10 元套餐的下单请求，useBalance 分用余额抵。
func (m *rbMoney) orderBody(useBalance int64) string {
	return fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","new_copy":true,"use_balance":%d,"label":"跨版本-%s"}`, m.planID, m.priceID, useBalance, randHex(6))
}

func orderID(t *testing.T, body []byte) uuid.UUID {
	t.Helper()
	var o struct {
		OrderID uuid.UUID `json:"order_id"`
	}
	if json.Unmarshal(body, &o) != nil || o.OrderID == uuid.Nil {
		t.Fatal("下单响应里没有订单号")
	}
	return o.OrderID
}

// local 是本进程的新版真引擎上的 rbClient（造数用），写请求同样带新的 Idempotency-Key。
func (m *rbMoney) local() rbClient {
	return rbClient{t: m.t, do: func(admin bool, method, path, body string, hdr map[string]string) (int, []byte) {
		eng := m.pub
		if admin {
			eng = m.adm
		}
		h := map[string]string{}
		for k, v := range hdr {
			h[k] = v
		}
		if method != http.MethodGet {
			h["Idempotency-Key"] = uuid.NewString()
		}
		st, b := m.do(eng, method, path, body, h)
		return st, []byte(b)
	}}
}

// payPart 用户端下单（余额抵 useBalance 分），剩下的发起易支付；回订单与商户单号。
func (m *rbMoney) payPart(tok string, useBalance int64) (uuid.UUID, string) {
	m.t.Helper()
	st, body := m.api(m.pub, tok, http.MethodPost, "/v1/orders", m.orderBody(useBalance))
	if st != http.StatusCreated && st != http.StatusOK {
		m.t.Fatalf("下单 %d %s", st, body)
	}
	id := orderID(m.t, []byte(body))
	if st, body := m.api(m.pub, tok, http.MethodPost, "/v1/orders/"+id.String()+"/pay", `{"provider":"`+m.code+`"}`); st != http.StatusCreated {
		m.t.Fatalf("发起支付 %d %s", st, body)
	}
	var otn string
	m.scan(`SELECT out_trade_no FROM payment_intents WHERE order_id = ? ORDER BY created_at DESC LIMIT 1`, []any{id}, &otn)
	return id, otn
}

func (m *rbMoney) status(order uuid.UUID) string {
	m.t.Helper()
	var st string
	m.scan(`SELECT status FROM orders WHERE id = ?`, []any{order}, &st)
	return st
}

// userEntries 是用户余额科目上的分录条数与借、贷合计（分）。
func (m *rbMoney) userEntries(uid uuid.UUID) (n, debit, credit int64) {
	m.t.Helper()
	m.scan(`SELECT count(*), COALESCE(SUM(CASE WHEN e.direction = 'debit' THEN e.amount END) * 100, 0)::bigint,
	               COALESCE(SUM(CASE WHEN e.direction = 'credit' THEN e.amount END) * 100, 0)::bigint
	          FROM ledger_entries e JOIN ledger_accounts a ON a.id = e.account_id
	         WHERE a.owner_user_id = ? AND a.account_type = 'user_balance'`, []any{uid}, &n, &debit, &credit)
	return n, debit, credit
}

// 1 支付回调与履约只一次：新版建单发起支付，上一生产收到回调履约，新版再收到渠道重推不再履约、不再记账。
func (m *rbMoney) paidOnce() rbGroup {
	var tok string
	var order uuid.UUID
	var otn string
	var txns int64
	check := func(c rbClient) {
		if m.status(order) != "fulfilled" || m.count(`SELECT count(*) FROM subscriptions WHERE source_order_id = ?`, order) != 1 ||
			m.count(`SELECT count(*) FROM payments WHERE order_id = ?`, order) != 1 {
			c.t.Error("订单应履约一次：一份订阅、一笔收款")
		}
		if !strings.Contains(string(c.call(false, tok, http.MethodGet, "/v1/orders/"+order.String(), "", http.StatusOK)), `"fulfilled"`) {
			c.t.Error("用户端看到的订单不是已履约")
		}
	}
	return rbGroup{name: "callback_fulfil_once",
		seed: func() {
			_, tok = m.user()
			order, otn = m.payPart(tok, 0)
		},
		steps: [2]func(rbClient){
			func(c rbClient) {
				c.callback(m.code, "RB-PAID-1", otn, 1000)
				check(c)
				txns = m.count(`SELECT count(*) FROM ledger_transactions WHERE source_id = ?`, order)
			},
			func(c rbClient) {
				c.callback(m.code, "RB-PAID-1", otn, 1000)
				check(c)
				if n := m.count(`SELECT count(*) FROM ledger_transactions WHERE source_id = ?`, order); n != txns || txns == 0 {
					c.t.Errorf("重推后订单的账 %d 笔，之前 %d 笔", n, txns)
				}
			},
		}}
}

// 2 余额支付扣款与分录：新版下单余额抵 4 元（预留）、其余走渠道；上一生产收款结算、再用余额全额买一份；
// 新版收到重推不动，再用余额买一份。余额科目只有一笔 50 元入账与 4 + 10 + 10 元三笔扣款。
func (m *rbMoney) balancePay() rbGroup {
	var uid uuid.UUID
	var tok, otn string
	var order uuid.UUID
	buyAll := func(c rbClient, want int64) {
		id := orderID(c.t, c.call(false, tok, http.MethodPost, "/v1/orders", m.orderBody(1000), http.StatusCreated))
		if m.status(id) != "fulfilled" || m.count(`SELECT count(*) FROM subscriptions WHERE source_order_id = ?`, id) != 1 {
			c.t.Error("余额全额付的单应当场履约")
		}
		if b := c.balance(tok); b != want {
			c.t.Errorf("余额 %d 分，应 %d", b, want)
		}
	}
	entries := func(c rbClient, debit int64) {
		if _, d, cr := m.userEntries(uid); d != debit || cr != 5000 {
			c.t.Errorf("余额科目借 %d 贷 %d，应借 %d 贷 5000", d, cr, debit)
		}
	}
	return rbGroup{name: "balance_debit_entries",
		seed: func() {
			uid, tok = m.user()
			m.credit(uid, 5000)
			order, otn = m.payPart(tok, 400)
			if m.count(`SELECT count(*) FROM balance_holds WHERE order_id = ? AND status = 'held' AND amount = 4`, order) != 1 {
				m.t.Fatal("下单应预留 4 元余额")
			}
		},
		steps: [2]func(rbClient){
			func(c rbClient) {
				c.callback(m.code, "RB-BAL-1", otn, 600)
				if m.status(order) != "fulfilled" || m.count(`SELECT count(*) FROM balance_holds WHERE order_id = ? AND status = 'captured'`, order) != 1 {
					c.t.Error("收款后订单应履约、预留应扣走")
				}
				if b := c.balance(tok); b != 4600 {
					c.t.Errorf("结算后余额 %d 分，应 4600", b)
				}
				buyAll(c, 3600)
				entries(c, 1400)
			},
			func(c rbClient) {
				c.callback(m.code, "RB-BAL-1", otn, 600)
				if b := c.balance(tok); b != 3600 {
					c.t.Errorf("重推后余额 %d 分，应 3600", b)
				}
				buyAll(c, 2600)
				entries(c, 2400)
				if m.count(`SELECT count(*) FROM balance_holds WHERE user_id = ? AND status <> 'captured'`, uid) != 0 {
					c.t.Error("不该留下没扣走或退回的预留")
				}
			},
		}}
}

// lateApplied 核对迟到款已转入余额：原单仍是已取消、没有订阅、只有一个已转入的 released_order 案，钱包 10 元。
func (m *rbMoney) lateApplied(c rbClient, uid uuid.UUID, tok string, order uuid.UUID) {
	c.t.Helper()
	if m.count(`SELECT count(*) FROM late_payment_cases WHERE order_id = ? AND case_kind = 'released_order' AND status = 'applied'`, order) != 1 ||
		m.count(`SELECT count(*) FROM late_payment_cases WHERE order_id = ?`, order) != 1 {
		c.t.Error("应有且只有一个已转入余额的迟到款案")
	}
	if m.status(order) != "cancelled" || m.count(`SELECT count(*) FROM subscriptions WHERE user_id = ?`, uid) != 0 {
		c.t.Error("迟到款不开通，原单仍是已取消")
	}
	if b := c.balance(tok); b != 1000 {
		c.t.Errorf("钱包 %d 分，应 1000", b)
	}
}

// 3 取消后的迟到款：A 新版取消、上一生产收到迟到款、新版收到重推；B 新版发起支付、上一生产取消（先查渠道）、新版收到迟到款。
// 取消时刻推早 2 分钟，落在自动重买窗口外（重买见 money_paths_repurchase_pg_test.go）。
func (m *rbMoney) latePay() rbGroup {
	var ua, ub uuid.UUID
	var ta, tb, otnA, otnB string
	var oa, ob uuid.UUID
	var entriesA int64
	backdate := func(order uuid.UUID) {
		m.exec(`UPDATE orders SET cancelled_at = cancelled_at - interval '2 minutes' WHERE id = ? AND status = 'cancelled'`, order)
	}
	return rbGroup{name: "late_payment_after_cancel",
		seed: func() {
			m.gw.mode.Store(gwUnpaid)
			ua, ta = m.user()
			oa, otnA = m.payPart(ta, 0)
			if st, b := m.api(m.pub, ta, http.MethodPost, "/v1/orders/"+oa.String()+"/cancel", ""); st != http.StatusOK {
				m.t.Fatalf("取消 %d %s", st, b)
			}
			backdate(oa)
			ub, tb = m.user()
			ob, otnB = m.payPart(tb, 0)
		},
		steps: [2]func(rbClient){
			func(c rbClient) {
				c.callback(m.code, "RB-LATE-A", otnA, 1000)
				m.lateApplied(c, ua, ta, oa)
				entriesA, _, _ = m.userEntries(ua)
				before := m.gw.queries.Load()
				c.call(false, tb, http.MethodPost, "/v1/orders/"+ob.String()+"/cancel", "", http.StatusOK)
				if m.status(ob) != "cancelled" || m.gw.queries.Load()-before != 1 {
					c.t.Error("取消前应向渠道查一次单，未付就取消")
				}
				backdate(ob)
			},
			func(c rbClient) {
				c.callback(m.code, "RB-LATE-A", otnA, 1000)
				m.lateApplied(c, ua, ta, oa)
				if n, _, _ := m.userEntries(ua); n != entriesA {
					c.t.Errorf("重推后余额科目 %d 条分录，之前 %d 条", n, entriesA)
				}
				c.callback(m.code, "RB-LATE-B", otnB, 1000)
				m.lateApplied(c, ub, tb, ob)
			},
		}}
}

// excessCase 是这张单的多收款挂账案（同一张单第二笔不同的渠道收款）。
func (m *rbMoney) excessCase(order uuid.UUID) string {
	m.t.Helper()
	var id string
	m.scan(`SELECT id::text FROM late_payment_cases WHERE order_id = ? AND case_kind = 'excess_capture'`, []any{order}, &id)
	return id
}

// markRefunded 后台把挂账案标成「渠道已退款」，核对案状态与冲销只有一笔、用户余额不动。
func (m *rbMoney) markRefunded(c rbClient, caseID string, want int, userTok string) {
	c.t.Helper()
	c.call(true, m.adminTok, http.MethodPost, "/v1/late-payments/"+caseID+"/mark-refunded", `{"reason":"用户重复付款，已在渠道后台全额原路退款"}`, want)
	var status string
	m.scan(`SELECT status FROM late_payment_cases WHERE id = ?`, []any{caseID}, &status)
	if status != "refunded" || m.count(`SELECT count(*) FROM ledger_transactions WHERE kind = 'late_payment_refunded'
	      AND source_id = (SELECT payment_id FROM late_payment_cases WHERE id = ?)`, caseID) != 1 {
		c.t.Error("挂账案应已退款、只冲销一笔")
	}
	// 冲销要整笔冲回 10 元挂账：借挂账、贷渠道现金各 10 元，没有别的分录
	var legs, suspense, cash int64
	m.scan(`SELECT count(*),
	               COALESCE(SUM(CASE WHEN a.account_type = 'late_payment_suspense' AND e.direction = 'debit' THEN e.amount END) * 100, 0)::bigint,
	               COALESCE(SUM(CASE WHEN a.account_type = 'channel_cash' AND e.direction = 'credit' THEN e.amount END) * 100, 0)::bigint
	          FROM ledger_entries e JOIN ledger_accounts a ON a.id = e.account_id
	         WHERE e.transaction_id = (SELECT refund_txn_id FROM late_payment_cases WHERE id = ?)`, []any{caseID}, &legs, &suspense, &cash)
	if legs != 2 || suspense != 1000 || cash != 1000 {
		c.t.Errorf("冲销分录 %d 条、冲挂账 %d 分、冲渠道 %d 分，应 2 条各 1000 分", legs, suspense, cash)
	}
	if c.balance(userTok) != 0 {
		c.t.Error("渠道退款不动用户余额")
	}
}

// 4 退款挂账与冲销重试：A 新版收两笔（多收款挂账），上一生产在后台看到并标记已退款，新版重试标记 409；
// B 上一生产收两笔挂账，新版标记、再重试 409。
func (m *rbMoney) suspenseRefund() rbGroup {
	var ta, tb, otnB string
	var oa, ob uuid.UUID
	var caseA string
	return rbGroup{name: "suspense_refund_retry",
		seed: func() {
			_, ta = m.user()
			var otnA string
			oa, otnA = m.payPart(ta, 0)
			for _, ref := range []string{"RB-EX-A1", "RB-EX-A2"} {
				if st, b := m.epayCallback(m.code, ref, otnA, 1000); st != http.StatusOK || b != "success" {
					m.t.Fatalf("回调 %s %d %s", ref, st, b)
				}
			}
			caseA = m.excessCase(oa)
			_, tb = m.user()
			ob, otnB = m.payPart(tb, 0)
		},
		steps: [2]func(rbClient){
			func(c rbClient) {
				if !strings.Contains(string(c.call(true, m.adminTok, http.MethodGet, "/v1/late-payments?status=suspense", "", http.StatusOK)), caseA) {
					c.t.Error("后台挂账列表里没有新版留下的案")
				}
				m.markRefunded(c, caseA, http.StatusOK, ta)
				c.callback(m.code, "RB-EX-B1", otnB, 1000)
				c.callback(m.code, "RB-EX-B2", otnB, 1000)
				if m.status(ob) != "fulfilled" || m.count(`SELECT count(*) FROM late_payment_cases WHERE order_id = ? AND case_kind = 'excess_capture' AND status = 'suspense'`, ob) != 1 {
					c.t.Error("第二笔收款应进多收款挂账")
				}
			},
			func(c rbClient) {
				m.markRefunded(c, caseA, http.StatusConflict, ta)
				caseB := m.excessCase(ob)
				m.markRefunded(c, caseB, http.StatusOK, tb)
				m.markRefunded(c, caseB, http.StatusConflict, tb)
				if m.status(oa) != "fulfilled" || m.status(ob) != "fulfilled" {
					c.t.Error("原订单仍应是已履约")
				}
			},
		}}
}

// links 是用户端订阅链接列表：订阅 → 链接。
func (c rbClient) links(tok string) map[string]string {
	c.t.Helper()
	var l struct {
		Links []struct {
			SubscriptionID string `json:"subscription_id"`
			URL            string `json:"url"`
		} `json:"links"`
	}
	if json.Unmarshal(c.call(false, tok, http.MethodGet, "/v1/me/subscription-links", "", http.StatusOK), &l) != nil {
		c.t.Error("链接列表不是 JSON")
	}
	out := map[string]string{}
	for _, x := range l.Links {
		out[x.SubscriptionID] = x.URL
	}
	return out
}

// 5 普通订阅归属、换链、旧链失效：新版开通拿到链接；上一生产只认主人，换链后旧链拉不到；新版读到上一生产换出的链接，再换一次。
// 同一份订阅 10 分钟只能换一次（主人与别人各算各的），再升前把共用 Redis 的时钟拨快 11 分钟（回滚到修好再升不会更快）。
func (m *rbMoney) linkRotate() rbGroup {
	var tok, other, sub string
	var dead []string
	cur := ""
	rotate := func(c rbClient) {
		c.call(false, other, http.MethodPost, "/v1/me/subscriptions/"+sub+"/rotate", "", http.StatusNotFound)
		if _, ok := c.links(other)[sub]; ok {
			c.t.Error("别人的链接列表里出现了这份订阅")
		}
		if got := c.links(tok)[sub]; got != cur || c.pull(cur) != http.StatusOK {
			c.t.Error("主人的链接对不上或拉不到")
		}
		var r struct{ URL string }
		if json.Unmarshal(c.call(false, tok, http.MethodPost, "/v1/me/subscriptions/"+sub+"/rotate", "", http.StatusOK), &r) != nil || r.URL == "" || r.URL == cur {
			c.t.Fatal("换链没有给出新链接")
		}
		dead, cur = append(dead, cur), r.URL
		for _, d := range dead {
			if c.pull(d) == http.StatusOK {
				c.t.Error("换链后旧链接还能拉取")
			}
		}
		if c.pull(cur) != http.StatusOK || c.links(tok)[sub] != cur {
			c.t.Error("新链接拉不到或不在列表里")
		}
	}
	return rbGroup{name: "subscription_owner_rotate",
		seed: func() {
			var uid uuid.UUID
			uid, tok = m.user()
			_, other = m.user()
			m.credit(uid, 1000)
			if st, b := m.api(m.pub, tok, http.MethodPost, "/v1/orders", m.orderBody(1000)); st != http.StatusCreated {
				m.t.Fatalf("开通 %d %s", st, b)
			}
			m.scan(`SELECT id::text FROM subscriptions WHERE user_id = ?`, []any{uid}, &sub)
			if cur = m.local().links(tok)[sub]; cur == "" || m.local().pull(cur) != http.StatusOK {
				m.t.Fatal("新版开通后拿不到或拉不到链接")
			}
		},
		steps: [2]func(rbClient){rotate, func(c rbClient) {
			m.mr.FastForward(11 * time.Minute)
			rotate(c)
		}},
	}
}

// rbNode 是一个单买节点：商品月付 10 元，买家在上面的授权。
type rbNode struct {
	id, price, grant uuid.UUID
}

// buyNode 用余额全额买（或续）这个节点一个月，放进 sub 这份订阅；回订单。
func buyNode(c rbClient, tok string, n rbNode, sub string) uuid.UUID {
	c.t.Helper()
	return orderID(c.t, c.call(false, tok, http.MethodPost, "/v1/me/node-orders",
		fmt.Sprintf(`{"price_id":"%s","subscription_id":"%s","use_balance":1000}`, n.price, sub), http.StatusCreated))
}

// period 是这张单记下的付费段的起止；没记就失败。
func (m *rbMoney) period(order uuid.UUID) (start, end time.Time) {
	m.t.Helper()
	m.scan(`SELECT starts_at, ends_at FROM order_node_periods WHERE order_id = ?`, []any{order}, &start, &end)
	return start, end
}

// renewAndGift 在已买一个月的授权上续一个月（核对记下的付费段接在上一段后面），再由后台把到期延后 20 天（送的，不进付费段）。
func (m *rbMoney) renewAndGift(c rbClient, tok string, n rbNode, sub string) {
	c.t.Helper()
	expiry := func() time.Time {
		var t time.Time
		m.scan(`SELECT expires_at FROM node_grants WHERE id = ?`, []any{n.grant}, &t)
		return t
	}
	before := expiry()
	renewal := buyNode(c, tok, n, sub)
	exp := expiry()
	// 续的那一段从续费前的到期起、到续费后的到期止，正好一个自然月（夏令时最多差一小时）；送的天数之后加，不进这一段
	start, end := m.period(renewal)
	if month := end.Sub(before.UTC().AddDate(0, 1, 0)); !start.Equal(before) || !end.Equal(exp) || month < -time.Hour || month > time.Hour ||
		m.count(`SELECT count(*) FROM order_node_periods WHERE grant_id = ?`, n.grant) != 2 {
		c.t.Fatal("续费记下的付费段应从续费前的到期起、正好一个月，到续费后的到期止")
	}
	c.call(true, m.adminTok, http.MethodPatch, "/v1/node-grants/"+n.grant.String(),
		fmt.Sprintf(`{"expires_at":%q}`, exp.Add(20*24*time.Hour).Format(time.RFC3339Nano)), http.StatusOK)
}

// rewind 把这条授权、它的付费段与购买单整体推早 40 天（等同于第一段用完、第二段用了一部分之后才删）。
// 只在一次性测试库里改，绕只追加表的守卫同 testkit.Truncate。
func (m *rbMoney) rewind(grant uuid.UUID) {
	m.t.Helper()
	err := m.db.Conn(context.Background()).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SET LOCAL session_replication_role = replica`).Error; err != nil {
			return err
		}
		for _, q := range []string{
			`UPDATE orders SET paid_at = paid_at - interval '40 days', fulfilled_at = fulfilled_at - interval '40 days'
			  WHERE id IN (SELECT order_id FROM order_node_periods WHERE grant_id = ?)`,
			`UPDATE order_node_periods SET starts_at = starts_at - interval '40 days', ends_at = ends_at - interval '40 days' WHERE grant_id = ?`,
			`UPDATE node_grants SET expires_at = expires_at - interval '40 days' WHERE id = ?`,
		} {
			if err := tx.Exec(q, grant).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		m.t.Fatal(err)
	}
}

// nodeWant 按规则独立算这条授权此刻的应退（分）：每张单记下的付费段 10 元 × 剩余天数 ÷ 总天数，向零截断；
// 剩余天数向上取整、总天数按天四舍五入；送的 20 天不在任何一段里，不退。回滚检查里两段分别是用完的与用了一部分的。
func (m *rbMoney) nodeWant(grant uuid.UUID) int64 {
	m.t.Helper()
	rows, err := m.db.Conn(context.Background()).Raw(`SELECT starts_at, ends_at FROM order_node_periods WHERE grant_id = ?`, grant).Rows()
	if err != nil {
		m.t.Fatal(err)
	}
	defer rows.Close()
	const day = 24 * time.Hour
	var want int64
	var partial int
	for rows.Next() {
		var start, end time.Time
		if err := rows.Scan(&start, &end); err != nil {
			m.t.Fatal(err)
		}
		days := int64((end.Sub(start) + day/2) / day)
		left := min(max(int64((time.Until(end)+day-1)/day), 0), days)
		if left > 0 && left < days {
			partial++
		}
		want += 1000 * left / days
	}
	if partial != 1 || want <= 0 || want >= 1000 {
		m.t.Fatalf("夹具应正好有一段用了一部分，应退 %d 分", want)
	}
	return want
}

// deleteNode 后台删节点：预检的退款合计要等于 want，带着它删；余额正好多 want。
func (m *rbMoney) deleteNode(c rbClient, tok string, n rbNode, want int64) {
	c.t.Helper()
	var p struct {
		RowVersion  int64 `json:"row_version"`
		RefundTotal int64 `json:"refund_total"`
		RefundUsers int   `json:"refund_users"`
	}
	if json.Unmarshal(c.call(true, m.adminTok, http.MethodGet, "/v1/nodes/"+n.id.String()+"/delete-preview", "", http.StatusOK), &p) != nil ||
		p.RefundTotal != want || p.RefundUsers != 1 {
		c.t.Fatalf("删节点预检退 %d 分（%d 人），应退 %d 分", p.RefundTotal, p.RefundUsers, want)
	}
	before := c.balance(tok)
	c.call(true, m.adminTok, http.MethodDelete, "/v1/nodes/"+n.id.String(),
		fmt.Sprintf(`{"row_version":%d,"reason":"跨版本验证：节点下线退款","expected_refund":%d}`, p.RowVersion, want), http.StatusOK)
	if b := c.balance(tok); b != before+want {
		c.t.Errorf("退款后余额 %d 分，应 %d", b, before+want)
	}
	m.refunded(c, n.grant, want)
}

// refunded 核对这条授权已收回、只有一笔退款且金额是 want 分。
func (m *rbMoney) refunded(c rbClient, grant uuid.UUID, want int64) {
	c.t.Helper()
	var n, cents int64
	m.scan(`SELECT count(*), COALESCE(SUM(e.amount) * 100, 0)::bigint FROM ledger_transactions x
	          JOIN ledger_entries e ON e.transaction_id = x.id AND e.direction = 'credit'
	         WHERE x.kind = 'node_grant_refund' AND x.source_id = ?`, []any{grant}, &n, &cents)
	if n != 1 || cents != want || m.count(`SELECT count(*) FROM node_grants WHERE id = ? AND status = 'revoked'`, grant) != 1 {
		c.t.Errorf("授权应收回并退一笔 %d 分，实际 %d 笔共 %d 分", want, n, cents)
	}
}

// 6 节点授权付费段与准确退款，两条授权都是「买一个月 → 续一个月 → 后台送 20 天 → 过了 40 天」：
// 按记下的付费段，第一段用完、第二段退剩余天数，送的 20 天不退（没有记段时按到期往回估，第二段会整段退）。
// X 全在新版办好，上一生产删节点，新版再删 404、不再退；Y 新版买、上一生产续费并送天数，新版删节点按上一生产记的段退。
func (m *rbMoney) nodeRefund() rbGroup {
	var tok, sub string
	var x, y rbNode
	var wantX int64
	return rbGroup{name: "node_paid_period_refund",
		seed: func() {
			var uid uuid.UUID
			uid, tok = m.user()
			m.credit(uid, 10000)
			if st, b := m.api(m.pub, tok, http.MethodPost, "/v1/orders", m.orderBody(1000)); st != http.StatusCreated {
				m.t.Fatalf("开通 %d %s", st, b)
			}
			m.scan(`SELECT id::text FROM subscriptions WHERE user_id = ?`, []any{uid}, &sub)
			for _, n := range []*rbNode{&x, &y} {
				n.id, _, n.price = m.nodeProductForSale(1000)
				m.scan(`SELECT grant_id FROM order_node_periods WHERE order_id = ?`, []any{buyNode(m.local(), tok, *n, sub)}, &n.grant)
			}
			m.renewAndGift(m.local(), tok, x, sub)
			m.rewind(x.grant)
		},
		steps: [2]func(rbClient){
			func(c rbClient) {
				wantX = m.nodeWant(x.grant)
				m.deleteNode(c, tok, x, wantX)
				m.renewAndGift(c, tok, y, sub)
				m.rewind(y.grant)
			},
			func(c rbClient) {
				before := c.balance(tok)
				c.call(true, m.adminTok, http.MethodDelete, "/v1/nodes/"+x.id.String(), `{"row_version":1,"reason":"跨版本验证：重复删除","expected_refund":0}`, http.StatusNotFound)
				m.refunded(c, x.grant, wantX)
				if c.balance(tok) != before {
					c.t.Error("重复删除不该再退")
				}
				m.deleteNode(c, tok, y, m.nodeWant(y.grant))
			},
		}}
}
