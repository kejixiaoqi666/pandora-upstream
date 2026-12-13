package app

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// 分销礼品卡走真实装配：后台设卡密前缀 → 分销商按折扣扣余额批量开卡（每张卡一份待激活分销订阅）→
// 取卡密 → 公共兑换站兑换、查询、重置；错卡、未兑换、重复兑换各回统一的话；两位分销商的卡、开卡记录、卡密互不相见。
func TestResellerCardsFlow(t *testing.T) {
	s := newStack(t)
	_, admTok := s.admin()
	planID, priceID := s.planWithServingNode(1000)

	if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/settings/reseller",
		`{"enabled":true,"discount_bp":2000,"daily_limit":50,"card_prefix":"tq"}`); st != http.StatusOK {
		t.Fatalf("开分销: %d %s", st, b)
	}
	if st, b := s.api(s.adm, admTok, http.MethodGet, "/v1/settings/reseller", ""); st != http.StatusOK || !strings.Contains(b, `"card_prefix":"TQ"`) {
		t.Fatalf("卡密前缀应存成大写 TQ: %d %s", st, b)
	}
	if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/settings/reseller",
		`{"enabled":true,"discount_bp":2000,"daily_limit":50,"card_prefix":"T-Q"}`); st != http.StatusUnprocessableEntity {
		t.Fatalf("前缀带符号应 422: %d %s", st, b)
	}
	if st, b := s.api(s.adm, admTok, http.MethodPut, "/v1/subscription-domains",
		`{"groups":[{"name":"默认","is_default":true,"domains":[{"base_url":"https://sub.example.test","weight":100}],"user_group_ids":[]},{"name":"分销","is_reseller":true,"domains":[{"base_url":"https://rsub.example.test","weight":100}],"user_group_ids":[]}]}`); st != http.StatusOK {
		t.Fatalf("分销订阅域名: %d %s", st, b)
	}

	// 两位分销商，各充 50 元
	reseller := func(tag string) (uuid.UUID, string) {
		uid, tok := s.user()
		if st, b := s.api(s.adm, admTok, http.MethodPost, fmt.Sprintf("/v1/users/%s/balance", uid),
			`{"amount":5000,"reason":"分销开卡余额"}`); st != http.StatusOK && st != http.StatusCreated {
			t.Fatalf("充值: %d %s", st, b)
		}
		if st, b := s.api(s.pub, tok, http.MethodPost, "/v1/me/reseller/apply", `{"contact":"@`+tag+`"}`); st != http.StatusCreated && st != http.StatusOK {
			t.Fatalf("申请: %d %s", st, b)
		}
		_, bApps := s.api(s.adm, admTok, http.MethodGet, "/v1/reseller/applications?status=pending", "")
		for _, ap := range decode[struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}](t, bApps).Items {
			if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/reseller/applications/"+ap.ID+"/approve", `{}`); st != http.StatusOK && st != http.StatusNoContent {
				t.Fatalf("批准: %d %s", st, b)
			}
		}
		return uid, tok
	}
	aID, aTok := reseller("ra")
	bID, bTok := reseller("rb")

	type opened struct {
		BatchID   string `json:"batch_id"`
		Count     int    `json:"count"`
		UnitPrice int64  `json:"unit_price"`
		Total     int64  `json:"total"`
	}
	open := func(tok string, n int) opened {
		t.Helper()
		st, b := s.api(s.pub, tok, http.MethodPost, "/v1/me/reseller/cards/open",
			fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","count":%d}`, planID, priceID, n))
		if st != http.StatusCreated {
			t.Fatalf("开卡: %d %s", st, b)
		}
		if strings.Contains(b, "TQ") {
			t.Fatalf("开卡响应不该带卡密（会进幂等存档）: %s", b)
		}
		return decode[opened](t, b)
	}
	codesOf := func(tok, batch string) (int, []string) {
		st, b := s.api(s.pub, tok, http.MethodGet, "/v1/me/reseller/card-batches/"+batch+"/codes", "")
		if st != http.StatusOK {
			return st, nil
		}
		return st, decode[struct {
			Codes []string `json:"codes"`
		}](t, b).Codes
	}

	oa := open(aTok, 3)
	if oa.Count != 3 || oa.UnitPrice != 800 || oa.Total != 2400 {
		t.Fatalf("按 8 折开 3 张应单价 8 元共 24 元: %+v", oa)
	}
	if st, b := s.api(s.pub, aTok, http.MethodGet, "/v1/me/balance", ""); st != http.StatusOK || !strings.Contains(b, "2600") {
		t.Fatalf("余额应扣到 26 元: %d %s", st, b)
	}
	if n := s.count(`SELECT count(*) FROM subscriptions s JOIN reseller_cards c ON c.subscription_id = s.id
		WHERE s.user_id = ? AND s.reseller AND s.activation_pending`, aID); n != 3 {
		t.Fatalf("应有 3 份待激活分销订阅挂着卡，got %d", n)
	}
	ob := open(bTok, 1)

	_, codes := codesOf(aTok, oa.BatchID)
	if len(codes) != 3 {
		t.Fatalf("应取回 3 个卡密: %v", codes)
	}
	for _, c := range codes {
		if len(c) != len("TQ-XXXX-XXXX-XXXX") || !strings.HasPrefix(c, "TQ-") {
			t.Fatalf("卡密格式不对: %q", c)
		}
	}
	// 隔离：B 取不到 A 这批的卡密，列表、开卡记录只见自己的
	if st, got := codesOf(bTok, oa.BatchID); st == http.StatusOK && len(got) > 0 {
		t.Fatalf("B 不该取到 A 的卡密: %v", got)
	}
	_, bCodes := codesOf(bTok, ob.BatchID)
	if len(bCodes) != 1 {
		t.Fatalf("B 自己一张: %v", bCodes)
	}
	if st, b := s.api(s.pub, bTok, http.MethodGet, "/v1/me/reseller/cards", ""); st != http.StatusOK || !strings.Contains(b, `"total":1`) || strings.Contains(b, oa.BatchID) {
		t.Fatalf("B 的卡列表只该有自己 1 张: %d %s", st, b)
	}
	if st, b := s.api(s.pub, bTok, http.MethodGet, "/v1/me/reseller/card-batches", ""); st != http.StatusOK || strings.Contains(b, oa.BatchID) || !strings.Contains(b, ob.BatchID) {
		t.Fatalf("B 的开卡记录只该有自己的: %d %s", st, b)
	}
	if st, b := s.api(s.pub, aTok, http.MethodGet, "/v1/me/reseller/cards?redeemed=0", ""); st != http.StatusOK || !strings.Contains(b, `"total":3`) || strings.Contains(b, codes[0]) {
		t.Fatalf("A 的卡列表 3 张、只给打码的卡密: %d %s", st, b)
	}

	// 公共兑换站：每次换个 IP，免得撞按 IP 限频
	ipN := 0
	card := func(action, code string) (int, string) {
		ipN++
		return s.do(s.pub, http.MethodPost, "/v1/reseller-cards/"+action, `{"code":"`+code+`"}`,
			map[string]string{"X-Real-IP": fmt.Sprintf("203.0.113.%d", ipN)})
	}
	const unusable = "这张卡不能用，请核对卡密"
	for _, bad := range []string{"TQ-AAAA-BBBB-CCCC", "XX", strings.Replace(codes[0], "TQ", "QQ", 1)} {
		if st, b := card("redeem", bad); st != http.StatusNotFound || !strings.Contains(b, unusable) {
			t.Fatalf("错卡 %q 应统一回不能用: %d %s", bad, st, b)
		}
	}
	if st, b := card("query", codes[0]); st != http.StatusConflict || strings.Contains(b, "link") {
		t.Fatalf("未兑换先查应提示去兑换: %d %s", st, b)
	}
	if st, b := card("reset", codes[0]); st != http.StatusConflict {
		t.Fatalf("未兑换不能重置: %d %s", st, b)
	}
	// 小写、不带横线也认
	loose := strings.ToLower(strings.ReplaceAll(codes[0], "-", ""))
	st, b := card("redeem", loose)
	if st != http.StatusOK || strings.Contains(b, `"link"`) || !strings.Contains(b, "····") || strings.Contains(b, codes[0]) {
		t.Fatalf("兑换成功只回打码卡密与套餐，不给链接: %d %s", st, b)
	}
	if st, b := card("redeem", codes[0]); st != http.StatusConflict {
		t.Fatalf("重复兑换应提示去查询: %d %s", st, b)
	}
	st, b = card("query", codes[0])
	if st != http.StatusOK || !strings.Contains(b, `"link":"https://rsub.example.test/`) {
		t.Fatalf("兑换后查询应给分销订阅链接: %d %s", st, b)
	}
	oldLink := decode[struct {
		Link string `json:"link"`
	}](t, b).Link
	st, b = card("reset", codes[0])
	newLink := decode[struct {
		Link string `json:"link"`
	}](t, b).Link
	if st != http.StatusOK || newLink == "" || newLink == oldLink {
		t.Fatalf("重置应换新链接: %d %s", st, b)
	}
	if st, b := card("query", codes[0]); st != http.StatusOK || !strings.Contains(b, newLink) {
		t.Fatalf("重置后查询应是新链接: %d %s", st, b)
	}
	if n := s.count(`SELECT count(*) FROM reseller_cards WHERE reseller_id = ? AND redeemed_at IS NOT NULL`, aID); n != 1 {
		t.Fatalf("A 应有 1 张已兑换，got %d", n)
	}
	// 已兑换的卡密不再出现在取卡密里
	if _, left := codesOf(aTok, oa.BatchID); len(left) != 2 {
		t.Fatalf("取卡密只给未兑换的 2 张: %v", left)
	}
	// B 的卡照样能兑，归属不串：兑完 B 的卡列表 1 张已兑换，A 的不变
	if st, b := card("redeem", bCodes[0]); st != http.StatusOK {
		t.Fatalf("B 的卡兑换: %d %s", st, b)
	}
	if n := s.count(`SELECT count(*) FROM reseller_cards c JOIN subscriptions s ON s.id = c.subscription_id
		WHERE c.reseller_id <> s.user_id`); n != 0 {
		t.Fatalf("卡的分销商与订阅归属应一致，不一致 %d 张", n)
	}
	if n := s.count(`SELECT count(*) FROM reseller_cards WHERE reseller_id = ? AND redeemed_at IS NOT NULL`, bID); n != 1 {
		t.Fatalf("B 应有 1 张已兑换，got %d", n)
	}
	for _, act := range []string{"reseller.cards_opened", "reseller.card_redeemed", "reseller.card_reset"} {
		if n := s.count(`SELECT count(*) FROM audit_events WHERE action = ?`, act); n == 0 {
			t.Fatalf("缺审计 %s", act)
		}
	}

	// 简介与介绍：只本人能改，超长拒
	if st, b := s.api(s.pub, aTok, http.MethodPost, "/v1/me/reseller/intro", `{"intro":"`+strings.Repeat("字", 31)+`","about":""}`); st != http.StatusUnprocessableEntity {
		t.Fatalf("简介超 30 字应 422: %d %s", st, b)
	}
	if st, b := s.api(s.pub, aTok, http.MethodPost, "/v1/me/reseller/intro", `{"intro":"稳定好用","about":"售后找客服"}`); st != http.StatusOK && st != http.StatusNoContent {
		t.Fatalf("设简介: %d %s", st, b)
	}
	if st, b := s.api(s.pub, aTok, http.MethodGet, "/v1/me/reseller", ""); st != http.StatusOK || !strings.Contains(b, `"intro":"稳定好用"`) {
		t.Fatalf("分销中心应回简介: %d %s", st, b)
	}
	if st, b := s.api(s.pub, bTok, http.MethodGet, "/v1/me/reseller", ""); st != http.StatusOK || strings.Contains(b, "稳定好用") {
		t.Fatalf("B 不该看到 A 的简介: %d %s", st, b)
	}

	s.assertIntegrityClean()
}
