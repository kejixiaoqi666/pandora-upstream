package app

// 分销礼品卡的真实路径（功能来源 PR #228）：真路由、真服务、真库。只看 HTTP 响应与库里的事实。

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/money"
)

type giftEnv struct {
	s               *stack
	admTok          string
	resUID          uuid.UUID
	resTok          string
	planID, priceID uuid.UUID
}

// giftSetup 开分销、配分销专用域名，建一个余额 200 元、审核通过的分销商。
func giftSetup(t *testing.T) *giftEnv {
	s := newStack(t)
	_, admTok := s.admin()
	e := &giftEnv{s: s, admTok: admTok}
	e.planID, e.priceID = s.planWithServingNode(1000)
	if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/settings/reseller", `{"enabled":true,"discount_bp":2000,"daily_limit":200}`); st != http.StatusOK {
		t.Fatalf("开分销 %d %s", st, b)
	}
	if st, b := s.api(s.adm, admTok, http.MethodPut, "/v1/subscription-domains",
		`{"groups":[{"name":"默认","is_default":true,"domains":[{"base_url":"https://sub.example.test","weight":100}],"user_group_ids":[]},{"name":"分销","is_reseller":true,"domains":[{"base_url":"https://rsub.example.test","weight":100}],"user_group_ids":[]}]}`); st != http.StatusOK {
		t.Fatalf("分销域名 %d %s", st, b)
	}
	e.resUID, e.resTok = e.reseller(20000)
	e.release(true)
	return e
}

// release 在后台开关礼品卡的发布开关（release.reseller.gift_cards，迁移种成关）。
func (e *giftEnv) release(on bool) {
	const code = "release.reseller.gift_cards"
	body := `{"enabled":true,"reason":""}`
	if !on {
		body = `{"enabled":false,"reason":"测试关回去"}`
	}
	if st, b := e.s.api(e.s.adm, e.admTok, http.MethodPost, "/v1/switches/"+code, body); st != http.StatusOK {
		e.s.t.Fatalf("礼品卡发布开关 %d %s", st, b)
	}
}

// reseller 建一个审核通过、余额 cents 分的分销商。
func (e *giftEnv) reseller(cents int) (uuid.UUID, string) {
	s := e.s
	uid, tok := s.user()
	if st, b := s.api(s.adm, e.admTok, http.MethodPost, fmt.Sprintf("/v1/users/%s/balance", uid), fmt.Sprintf(`{"amount":%d,"reason":"礼品卡测试充值"}`, cents)); st != http.StatusOK && st != http.StatusCreated {
		s.t.Fatalf("加余额 %d %s", st, b)
	}
	if st, b := s.api(s.pub, tok, http.MethodPost, "/v1/me/reseller/apply", `{"contact":"@gift","channel":"tg","expected_volume":"10"}`); st != http.StatusCreated && st != http.StatusOK {
		s.t.Fatalf("申请 %d %s", st, b)
	}
	var app string
	s.scan(`SELECT id::text FROM reseller_applications WHERE user_id = ? AND status = 'pending'`, []any{uid}, &app)
	if st, b := s.api(s.adm, e.admTok, http.MethodPost, "/v1/reseller/applications/"+app+"/approve", `{}`); st != http.StatusOK && st != http.StatusNoContent {
		s.t.Fatalf("审核 %d %s", st, b)
	}
	return uid, tok
}

func (e *giftEnv) balance(uid uuid.UUID) int64 {
	var cents int64
	e.s.scan(`SELECT COALESCE((SELECT (balance * 100)::bigint FROM ledger_accounts WHERE owner_user_id = ? AND account_type = 'user_balance'), 0)`, []any{uid}, &cents)
	return cents
}

// prepaid 复原旧版库存：普通分销开通真扣款，再标成礼品卡，沿用旧版封存格式和迁移的预付默认值。
func (e *giftEnv) prepaid(n int) ([]string, int64) {
	s := e.s
	s.t.Helper()
	st, b := s.api(s.pub, e.resTok, http.MethodPost, "/v1/me/reseller/open", fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","count":%d}`, e.planID, e.priceID, n))
	got := decode[struct {
		IDs       []string `json:"subscription_ids"`
		UnitPrice int64    `json:"unit_price"`
		Total     int64    `json:"total"`
	}](s.t, b)
	if st != http.StatusCreated || len(got.IDs) != n || got.Total != int64(n)*got.UnitPrice {
		s.t.Fatalf("预付开通 %d %s", st, b)
	}
	keys, err := crypto.NewKeys(s.cfg.Secrets.MasterKey.Reveal())
	if err != nil {
		s.t.Fatal(err)
	}
	batch := uuid.Must(uuid.NewV7())
	s.exec(`INSERT INTO reseller_gift_card_batches (id,reseller_id,plan_id,price_id,count,unit_price,total)
		VALUES (?,?,?,?,?,?,?)`, batch, e.resUID, e.planID, e.priceID, n, money.FromCents(got.UnitPrice), money.FromCents(got.Total))
	ids := make([]string, n)
	for i, sub := range got.IDs {
		id := uuid.Must(uuid.NewV7()).String()
		code := strings.NewReplacer("0", "X", "1", "Y").Replace(strings.ToUpper(randHex(16)))
		sealed, err := s.svc.sealer.Seal([]byte(code), []byte("reseller-gift-code:"+id))
		if err != nil {
			s.t.Fatal(err)
		}
		hash := keys.HMAC(crypto.InfoHMACResellerGiftCard, []byte("code:"+code))
		s.exec(`UPDATE subscriptions SET gift_card=true WHERE id=? AND user_id=? AND reseller AND activation_pending`, sub, e.resUID)
		s.exec(`INSERT INTO reseller_gift_cards (id,reseller_id,batch_id,subscription_id,code_hash,code_tail,code_sealed,unit_price)
			VALUES (?,?,?,?,?,?,?,?)`, id, e.resUID, batch, sub, hash, code[12:], sealed, money.FromCents(got.UnitPrice))
		ids[i] = id
	}
	return ids, got.UnitPrice
}

func (e *giftEnv) openBody(n int) string {
	return fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","count":%d,"pay_on_redeem":true}`, e.planID, e.priceID, n)
}

// open 开 n 张兑换时扣款的卡，回卡 id 与参考单价（分）。
func (e *giftEnv) open(tok string, n int) ([]string, int64) {
	s := e.s
	s.t.Helper()
	st, b := s.api(s.pub, tok, http.MethodPost, "/v1/me/reseller/gift-cards/open", e.openBody(n))
	if st != http.StatusCreated {
		s.t.Fatalf("开卡 %d %s", st, b)
	}
	got := decode[struct {
		BatchID   string `json:"batch_id"`
		UnitPrice int64  `json:"unit_price"`
		Total     *int64 `json:"total"`
	}](s.t, b)
	if got.Total == nil || *got.Total != 0 {
		s.t.Fatalf("新卡开卡总额应为 0：%s", b)
	}
	var ids []string
	rows, err := s.db.Conn(s.t.Context()).Raw(`SELECT id::text FROM reseller_gift_cards WHERE batch_id = ? ORDER BY id`, got.BatchID).Rows()
	if err != nil {
		s.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		ids = append(ids, id)
	}
	if len(ids) != n {
		s.t.Fatalf("开了 %d 张，库里 %d 张", n, len(ids))
	}
	return ids, got.UnitPrice
}

func idsBody(ids ...string) string { return `{"ids":["` + strings.Join(ids, `","`) + `"]}` }

// reveal 取卡密，回 id → 完整卡密。
func (e *giftEnv) reveal(tok string, ids ...string) (int, map[string]string) {
	st, b := e.s.api(e.s.pub, tok, http.MethodPost, "/v1/me/reseller/gift-cards/reveal", idsBody(ids...))
	if st != http.StatusOK {
		return st, nil
	}
	got := decode[struct {
		Cards []struct{ ID, Code string }
	}](e.s.t, b)
	out := map[string]string{}
	for _, c := range got.Cards {
		out[c.ID] = c.Code
	}
	return st, out
}

func (e *giftEnv) refund(tok string, ids ...string) (int, string) {
	return e.s.api(e.s.pub, tok, http.MethodPost, "/v1/me/reseller/gift-cards/refund", idsBody(ids...))
}

type holding struct {
	HolderID string `json:"holder_id"`
	State    string `json:"state"`
	Link     string `json:"link"`
}

// public 调免登录的兑换接口（没有令牌，Host 是分销专用域名）。
func (e *giftEnv) public(path, body string) (int, string) {
	return e.s.do(e.s.pub, http.MethodPost, path, body, map[string]string{"Host": "rsub.example.test"})
}

func (e *giftEnv) redeem(code, pwd string) (int, string) {
	return e.public("/v1/redeem", fmt.Sprintf(`{"code":%q,"password":%q}`, code, pwd))
}

func TestResellerGiftCardPath(t *testing.T) {
	e := giftSetup(t)
	s := e.s
	before := e.balance(e.resUID)
	ids, unit := e.prepaid(3)
	if unit != 800 || e.balance(e.resUID) != before-3*unit {
		t.Fatalf("开卡按分销价扣款：单价 %d，余额 %d → %d", unit, before, e.balance(e.resUID))
	}
	a, b, c := ids[0], ids[1], ids[2]

	// 卡列表：三张库存，只给末尾 4 位，带兑换页地址
	st, body := s.api(s.pub, e.resTok, http.MethodGet, "/v1/me/reseller/gift-cards", "")
	page := decode[struct {
		Total     int            `json:"total"`
		Counts    map[string]int `json:"counts"`
		RedeemURL string         `json:"redeem_url"`
	}](t, body)
	if st != http.StatusOK || page.Total != 3 || page.Counts["stock"] != 3 || page.RedeemURL != "https://rsub.example.test/redeem" {
		t.Fatalf("卡列表 %d %s", st, body)
	}

	// 按卡号末尾查找：输入里的横线、小写与前缀都不影响（与兑换的规整同口径）
	var tailA string
	s.scan(`SELECT code_tail FROM reseller_gift_cards WHERE id = ?`, []any{a}, &tailA)
	st, body = s.api(s.pub, e.resTok, http.MethodGet, "/v1/me/reseller/gift-cards?tail="+url.QueryEscape("x-"+strings.ToLower(tailA)), "")
	found := decode[struct {
		Items []struct {
			ID        string `json:"id"`
			UnitPrice int64  `json:"unit_price"`
		} `json:"items"`
	}](t, body)
	if st != http.StatusOK || len(found.Items) < 1 || found.Items[0].UnitPrice != unit {
		t.Fatalf("按末尾找卡 %d %s", st, body)
	}
	if !slices.ContainsFunc(found.Items, func(it struct {
		ID        string `json:"id"`
		UnitPrice int64  `json:"unit_price"`
	}) bool {
		return it.ID == a
	}) {
		t.Fatalf("按末尾 %s 没找到卡", tailA)
	}

	// 礼品卡的订阅不出现在分销订阅列表里，旧入口对它一律当作不存在
	if st, body := s.api(s.pub, e.resTok, http.MethodGet, "/v1/me/reseller/subscriptions", ""); st != http.StatusOK || !strings.Contains(body, `"total":0`) {
		t.Fatalf("分销订阅列表里出现了礼品卡 %d %s", st, body)
	}
	var subA string
	s.scan(`SELECT subscription_id::text FROM reseller_gift_cards WHERE id = ?`, []any{a}, &subA)
	for _, p := range []string{"rotate", "pause", "resume", "destroy"} {
		if st, body := s.api(s.pub, e.resTok, http.MethodPost, "/v1/me/reseller/subscriptions/"+subA+"/"+p, ""); st != http.StatusNotFound {
			t.Fatalf("旧入口 %s 对礼品卡回 %d %s", p, st, body)
		}
	}
	for _, p := range []string{"usage", "detail", "destroy-preview"} {
		if st, body := s.api(s.pub, e.resTok, http.MethodGet, "/v1/me/reseller/subscriptions/"+subA+"/"+p, ""); st != http.StatusNotFound {
			t.Fatalf("旧入口 %s 对礼品卡回 %d %s", p, st, body)
		}
	}
	if st, body := s.api(s.pub, e.resTok, http.MethodPost, "/v1/me/reseller/renew", `{"subscription_ids":["`+subA+`"]}`); st == http.StatusOK || st == http.StatusCreated {
		t.Fatalf("礼品卡被续费了 %s", body)
	}

	// 别的分销商碰不到这些卡
	_, otherTok := e.reseller(1000)
	if st, _ := e.reveal(otherTok, a); st != http.StatusNotFound {
		t.Fatalf("别人取我的卡密回 %d", st)
	}
	if st, _ := e.refund(otherTok, b); st != http.StatusNotFound {
		t.Fatalf("别人退我的卡回 %d", st)
	}

	// 取出 a：之后不能自助退；没取出的 b 按实付全退，作废后不能再取
	st, codes := e.reveal(e.resTok, a)
	if st != http.StatusOK || len(codes[a]) != 19 {
		t.Fatalf("取卡密 %d %v", st, codes)
	}
	if st, body := e.refund(e.resTok, a); st != http.StatusConflict {
		t.Fatalf("取出过的卡退款回 %d %s", st, body)
	}
	mid := e.balance(e.resUID)
	if st, body := e.refund(e.resTok, b); st != http.StatusOK || !strings.Contains(body, fmt.Sprintf(`"total":%d`, unit)) || e.balance(e.resUID) != mid+unit {
		t.Fatalf("库存退款 %d %s，余额 %d → %d", st, body, mid, e.balance(e.resUID))
	}
	if st, _ := e.reveal(e.resTok, b); st != http.StatusConflict {
		t.Fatalf("作废的卡又取出了卡密：%d", st)
	}

	// 兑换：没取出过的、输错的回同一句话；取出的兑换成功，当场拿到分销域名上的链接，还没开始计时
	_, wrong := e.redeem("ZZZZ-ZZZZ-ZZZZ-ZZZZ", "redeem-pass-1")
	_, wrong2 := e.redeem("2345-6789-ABCD-EEEE", "redeem-pass-1")
	if errOf(t, wrong) != errOf(t, wrong2) || !strings.Contains(wrong, "用不了") {
		t.Fatalf("错卡密的回答不一致：%s / %s", wrong, wrong2)
	}
	st, body = e.redeem(strings.ToLower(codes[a]), "redeem-pass-1")
	h := decode[holding](t, body)
	if st != http.StatusOK || !strings.HasPrefix(h.Link, "https://rsub.example.test/") || h.State != "pending" || len(h.HolderID) != 14 {
		t.Fatalf("兑换 %d %s", st, body)
	}
	// 网络重试（同一卡密、同一密码）原样给回；换个密码就是卡密用不了
	if st, again := e.redeem(codes[a], "redeem-pass-1"); st != http.StatusOK || decode[holding](t, again) != h {
		t.Fatalf("重试 %d %s", st, again)
	}
	if st, other := e.redeem(codes[a], "redeem-pass-2"); st != http.StatusUnauthorized || strings.Contains(other, "rsub.example.test") {
		t.Fatalf("别人拿旧卡密兑换 %d %s", st, other)
	}
	if got, want := e.balance(e.resUID), before-2*unit; got != want {
		t.Fatalf("预付三张、退一张，兑换和重试不再扣款：余额 %d，期望 %d", got, want)
	}
	// 预览：兑换前看得到套餐，已兑换的标 redeemed，不给链接；输错的与没取出过的同一句话
	if st, p := e.public("/v1/redeem/preview", fmt.Sprintf(`{"code":%q}`, codes[a])); st != http.StatusOK || !strings.Contains(p, `"redeemed":true`) || strings.Contains(p, "rsub.example.test") {
		t.Fatalf("预览已兑换的卡 %d %s", st, p)
	}
	if st, p := e.public("/v1/redeem/preview", `{"code":"2345-6789-ABCD-EEEE"}`); st != http.StatusConflict || errOf(t, p) != errOf(t, wrong) {
		t.Fatalf("预览错卡密 %d %s", st, p)
	}
	// 兑换后分销商只看状态与时间，不能再取卡密
	if st, _ := e.reveal(e.resTok, a); st != http.StatusConflict {
		t.Fatalf("兑换后还能取卡密：%d", st)
	}

	// 管理编号 + 密码：查询与换链接；密码不对 401
	hb := fmt.Sprintf(`{"holder_id":%q,"password":"redeem-pass-1"}`, h.HolderID)
	if st, body := e.public("/v1/redeem/holder", hb); st != http.StatusOK || decode[holding](t, body) != h {
		t.Fatalf("查询 %d %s", st, body)
	}
	if st, _ := e.public("/v1/redeem/holder", fmt.Sprintf(`{"holder_id":%q,"password":"nope-nope-1"}`, h.HolderID)); st != http.StatusUnauthorized {
		t.Fatalf("错密码查询回 %d", st)
	}
	st, body = e.public("/v1/redeem/holder/rotate", hb)
	rotated := decode[holding](t, body)
	if st != http.StatusOK || rotated.Link == h.Link || rotated.HolderID != h.HolderID {
		t.Fatalf("换链接 %d %s", st, body)
	}
	oldPath, newPath := linkPath(t, h.Link), linkPath(t, rotated.Link)
	pull := func(p string) int {
		st, _ := s.do(s.pub, http.MethodGet, p, "", map[string]string{"Host": "rsub.example.test", "User-Agent": "clash-verge/v2.0.0"})
		return st
	}
	if pull(oldPath) == http.StatusOK {
		t.Fatal("换链接后旧链接还能拉取")
	}
	// 第一次 App 拉取才开始计时
	if st := pull(newPath); st != http.StatusOK {
		t.Fatalf("新链接拉取 %d", st)
	}
	if st, body := e.public("/v1/redeem/holder", hb); st != http.StatusOK || decode[holding](t, body).State != "live" {
		t.Fatalf("拉取后状态 %d %s", st, body)
	}

	// 暂停分销商：不能开卡、取卡密、退款；已取出的照常兑换，已兑换的照常查
	st2, codes2 := e.reveal(e.resTok, c)
	if st2 != http.StatusOK {
		t.Fatalf("取卡密 %d", st2)
	}
	if st, body := s.api(s.adm, e.admTok, http.MethodPatch, "/v1/resellers/"+e.resUID.String(), `{"status":"suspended"}`); st != http.StatusOK && st != http.StatusNoContent {
		t.Fatalf("暂停 %d %s", st, body)
	}
	if st, _ := s.api(s.pub, e.resTok, http.MethodPost, "/v1/me/reseller/gift-cards/open", e.openBody(1)); st != http.StatusForbidden {
		t.Fatalf("暂停后开卡回 %d", st)
	}
	if st, _ := e.reveal(e.resTok, c); st != http.StatusForbidden {
		t.Fatalf("暂停后取卡密回 %d", st)
	}
	if st, body := e.redeem(codes2[c], "redeem-pass-3"); st != http.StatusOK {
		t.Fatalf("暂停后兑换已取出的卡 %d %s", st, body)
	}
	if st, _ := e.public("/v1/redeem/holder", hb); st != http.StatusOK {
		t.Fatalf("暂停后客户查询回 %d", st)
	}

	// 凭证保密：卡密正文、管理编号、密码都不进审计
	for _, secret := range []string{codes[a][len(codes[a])-19:], strings.ReplaceAll(codes[a], "-", ""), h.HolderID, strings.ReplaceAll(h.HolderID, "-", ""), "redeem-pass-1"} {
		if n := s.count(`SELECT count(*) FROM audit_events WHERE data::text LIKE ?`, "%"+secret+"%"); n != 0 {
			t.Fatalf("审计里出现了凭证 %q", secret)
		}
	}
	s.assertLedgerBalanced()
}

// errOf 取错误响应的码与文案（不含每次不同的 request_id）。
func errOf(t *testing.T, body string) string {
	e := decode[struct {
		Error struct{ Code, Message string }
	}](t, body)
	return e.Error.Code + "|" + e.Error.Message
}

func linkPath(t *testing.T, link string) string {
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	return u.Path
}

// TestResellerGiftCardRaces：取卡密、退款、兑换在同一张卡上互斥（真提交，并发请求经真路由）。
func TestResellerGiftCardRaces(t *testing.T) {
	e := giftSetup(t)
	s := e.s
	const n = 8
	ids, unit := e.prepaid(n)
	afterOpen := e.balance(e.resUID)

	// 1. 每张卡同时取卡密与退款：只能成一个，另一个 409
	type pair struct{ reveal, refund int }
	got := make([]pair, n)
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(2)
		go func() { defer wg.Done(); got[i].reveal, _ = e.reveal(e.resTok, id) }()
		go func() { defer wg.Done(); got[i].refund, _ = e.refund(e.resTok, id) }()
	}
	wg.Wait()
	refunded, revealed := 0, []string{}
	for i, p := range got {
		switch {
		case p.reveal == http.StatusOK && p.refund == http.StatusConflict:
			revealed = append(revealed, ids[i])
		case p.refund == http.StatusOK && p.reveal == http.StatusConflict:
			refunded++
		default:
			t.Fatalf("卡 %d：取卡密 %d、退款 %d", i, p.reveal, p.refund)
		}
	}
	if e.balance(e.resUID) != afterOpen+int64(refunded)*unit {
		t.Fatalf("退了 %d 张，余额 %d → %d", refunded, afterOpen, e.balance(e.resUID))
	}

	// 2. 同一批库存卡用不同幂等键并发退款：只退一次
	more, _ := e.prepaid(2)
	base := e.balance(e.resUID)
	codes := make([]int, 4)
	for i := range codes {
		wg.Add(1)
		go func() { defer wg.Done(); codes[i], _ = e.refund(e.resTok, more...) }()
	}
	wg.Wait()
	ok := 0
	for _, c := range codes {
		if c == http.StatusOK {
			ok++
		} else if c != http.StatusConflict {
			t.Fatalf("并发退款回 %d", c)
		}
	}
	if ok != 1 || e.balance(e.resUID) != base+2*unit {
		t.Fatalf("并发退款成功 %d 次，余额 %d → %d", ok, base, e.balance(e.resUID))
	}

	// 3. 同一张取出的卡被两个人用不同密码同时兑换（各自还重试一次）：只有一人得到，他的两次拿到同一份
	if len(revealed) == 0 {
		revealed, _ = e.prepaid(1) // 退款可以赢下全部竞争。
	}
	_, cs := e.reveal(e.resTok, revealed[0])
	code := cs[revealed[0]]
	type res struct {
		st   int
		body string
	}
	out := make([]res, 4)
	for i := range out {
		wg.Add(1)
		go func() { defer wg.Done(); out[i].st, out[i].body = e.redeem(code, fmt.Sprintf("racer-pass-%d", i%2)) }()
	}
	wg.Wait()
	winners := map[int]string{}
	for i, r := range out {
		switch r.st {
		case http.StatusOK:
			if prev, seen := winners[i%2]; seen && prev != r.body {
				t.Fatalf("同一人的两次兑换给了不同的结果：%s / %s", prev, r.body)
			}
			winners[i%2] = r.body
		case http.StatusConflict, http.StatusUnauthorized:
			// 输家：同时到的回卡密用不了，后到的（卡已兑换）回管理密码不对
		default:
			t.Fatalf("并发兑换回 %d %s", r.st, r.body)
		}
	}
	if len(winners) != 1 {
		t.Fatalf("%d 个人兑换成功", len(winners))
	}
	if n := s.count(`SELECT count(*) FROM reseller_gift_cards WHERE id = ? AND redeemed_at IS NOT NULL AND code_sealed IS NULL`, revealed[0]); n != 1 {
		t.Fatal("兑换后卡没有记成已兑换或卡密没清")
	}
	s.assertLedgerBalanced()
}

// 模拟切换前已发行、兑换时扣款的密码卡，后续取码、兑换和管理都走真实入口。
func (e *giftEnv) legacyPasswordCard() (string, int64) {
	ids, unit := e.open(e.resTok, 1)
	e.s.exec(`UPDATE reseller_gift_cards SET shop_managed=false WHERE id=?`, ids[0])
	return ids[0], unit
}

// 管理编号错 5 次就锁满 15 分钟（gift_redeem.go 的 attempt）：第五次错时才重设期限，
// 所以错得慢的人在第一次尝试之后的 15 分钟窗口过了、第五次之后还没满 15 分钟时，仍然被拦。
func TestResellerGiftHolderLockout(t *testing.T) {
	e := giftSetup(t)
	id, _ := e.legacyPasswordCard()
	_, codes := e.reveal(e.resTok, id)
	st, body := e.redeem(codes[id], "redeem-pass-1")
	if st != http.StatusOK {
		t.Fatalf("兑换 %d %s", st, body)
	}
	h := decode[holding](t, body)
	e.open(e.resTok, 1)
	if st, _ := e.s.api(e.s.pub, e.resTok, "POST", "/v1/me/reseller/gift-cards/lookup", fmt.Sprintf(`{"code":%q}`, codes[id])); st != 404 {
		t.Fatalf("发新卡后卖家能查到旧密码卡订阅：%d", st)
	}
	wrong := fmt.Sprintf(`{"holder_id":%q,"password":"nope-nope-1"}`, h.HolderID)
	right := fmt.Sprintf(`{"holder_id":%q,"password":"redeem-pass-1"}`, h.HolderID)
	for i := 1; i <= 5; i++ {
		if i == 5 {
			e.s.mr.FastForward(14 * time.Minute)
		}
		if st, _ := e.public("/v1/redeem/holder", wrong); st != http.StatusUnauthorized {
			t.Fatalf("第 %d 次错密码回 %d", i, st)
		}
	}
	e.s.mr.FastForward(2 * time.Minute)
	if st, _ := e.public("/v1/redeem/holder", right); st != http.StatusTooManyRequests {
		t.Fatalf("错 5 次后 2 分钟（离第一次已过 16 分钟）还能查：%d", st)
	}
	e.s.mr.FastForward(14 * time.Minute)
	if st, _ := e.public("/v1/redeem/holder", right); st != http.StatusOK {
		t.Fatalf("锁满 15 分钟后对的密码回 %d", st)
	}
}

// 发布开关关着（迁移种成关）：不能开新卡、总览告诉页面；已开出的卡照常取卡密、退款。
func TestResellerGiftReleaseSwitch(t *testing.T) {
	e := giftSetup(t)
	ids, _ := e.open(e.resTok, 2)
	e.release(false)
	if st, b := e.s.api(e.s.pub, e.resTok, http.MethodPost, "/v1/me/reseller/gift-cards/open",
		e.openBody(1)); st != http.StatusServiceUnavailable {
		t.Fatalf("开关关着还能开卡：%d %s", st, b)
	}
	st, b := e.s.api(e.s.pub, e.resTok, http.MethodGet, "/v1/me/reseller", "")
	me := decode[struct {
		GiftReleased bool `json:"gift_released"`
		GiftAny      bool `json:"gift_any"`
	}](t, b)
	if st != http.StatusOK || me.GiftReleased || !me.GiftAny {
		t.Fatalf("总览 %d %s", st, b)
	}
	if st, _ := e.reveal(e.resTok, ids[0]); st != http.StatusOK {
		t.Fatalf("开关关着取不了已开的卡：%d", st)
	}
	if st, b := e.refund(e.resTok, ids[1]); st != http.StatusOK {
		t.Fatalf("开关关着退不了没取的卡：%d %s", st, b)
	}
}
