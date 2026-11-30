package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// adminLogin 后台登录并返回令牌（需事先 addAdmin）。
func adminLogin(t *testing.T, h *testHarness, ctx context.Context, email, pass string) Tokens {
	t.Helper()
	tok, err := h.S.Login(ctx, authn.AudienceAdmin, email, pass)
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}
	return tok
}

func TestRefreshRotateGraceReuse(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.7")
	h.Users.addUser("ref@example.com", "pass", UserStatusActive)

	tok, err := h.S.Login(ctx, authn.AudiencePublic, "ref@example.com", "pass")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	refresh1 := tok.Refresh

	tok2, err := h.S.Refresh(ctx, authn.AudiencePublic, refresh1)
	if err != nil {
		t.Fatalf("首次 refresh: %v", err)
	}
	if tok2.Refresh == "" {
		t.Fatal("轮换后应下发新 refresh")
	}
	refresh2 := tok2.Refresh

	tok3, err := h.S.Refresh(ctx, authn.AudiencePublic, refresh1)
	if err != nil {
		t.Fatalf("宽限期内用旧 refresh: %v", err)
	}
	if tok3.Refresh != refresh2 {
		t.Fatal("宽限期应把当前那一枚原样再发一遍")
	}
	if tok3.AccessToken == "" {
		t.Fatal("宽限期应发 access")
	}

	// 宽限不因再发延长：从第一次轮换算起过了 30 秒，旧的那枚照旧判重放
	h.Clock.Advance(31 * time.Second)
	_, err = h.S.Refresh(ctx, authn.AudiencePublic, refresh1)
	if !errors.Is(err, errSessionInvalid) {
		t.Fatalf("宽限外旧 refresh 应吊销会话: %v", err)
	}
	reuseAudit := 0
	for _, r := range h.Audit.events {
		if r.ev.Action == "session.refresh_reuse" {
			reuseAudit++
			// anonymous：不带 ActorID/Audience；被影响的用户放 ResourceID，audience 放 Data
			if r.ev.ActorID != nil || r.ev.Audience != "" || r.ev.ResourceType != "user" ||
				r.ev.ResourceID == nil || *r.ev.ResourceID != tok.UserID || r.ev.Data["audience"] != authn.AudiencePublic {
				t.Fatalf("refresh_reuse 审计字段: %+v", r.ev)
			}
		}
	}
	if reuseAudit != 1 {
		t.Fatalf("refresh_reuse 审计=%d want 1", reuseAudit)
	}

	_, err = h.S.Refresh(ctx, authn.AudiencePublic, refresh2)
	if !errors.Is(err, errSessionInvalid) {
		t.Fatalf("会话已吊销后 refresh2 也应失败: %v", err)
	}
}

// 轮换的响应没送到浏览器（关页、F5、断网）：浏览器仍拿着上一枚，宽限内再来一次就拿回有效的 cookie，过了宽限照常能用。
func TestRefreshLostResponseRecovers(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.7")
	h.Users.addUser("lost@example.com", "pass", UserStatusActive)
	tok, err := h.S.Login(ctx, authn.AudiencePublic, "lost@example.com", "pass")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	lost, err := h.S.Refresh(ctx, authn.AudiencePublic, tok.Refresh)
	if err != nil {
		t.Fatalf("首次 refresh（响应丢了）: %v", err)
	}
	h.Clock.Advance(10 * time.Second)
	again, err := h.S.Refresh(ctx, authn.AudiencePublic, tok.Refresh)
	if err != nil || again.Refresh != lost.Refresh {
		t.Fatalf("宽限内用上一枚应拿回当前那一枚 refresh: %+v %v", again, err)
	}
	h.Clock.Advance(5 * time.Minute)
	if _, err := h.S.Refresh(ctx, authn.AudiencePublic, again.Refresh); err != nil {
		t.Fatalf("拿回的那枚过了宽限也应照常可用: %v", err)
	}
	for _, r := range h.Audit.events {
		if r.ev.Action == "session.refresh_reuse" {
			t.Fatal("响应丢失不应记成重放")
		}
	}
}

// 偷到上一枚的人在宽限内拿到的是当前那一枚（与合法用户同一枚），再轮换一次：
// 合法用户手里那枚过了宽限再用，照旧判重放、吊销整条会话（攻击者那枚一起失效），不会被悄悄挤掉。
func TestRefreshGraceThenRotateStillDetectsReuse(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.7")
	h.Users.addUser("steal@example.com", "pass", UserStatusActive)
	tok, err := h.S.Login(ctx, authn.AudiencePublic, "steal@example.com", "pass")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	legit, err := h.S.Refresh(ctx, authn.AudiencePublic, tok.Refresh)
	if err != nil {
		t.Fatalf("合法用户轮换: %v", err)
	}
	// 攻击者在宽限内用上一枚，两次
	for i := 0; i < 2; i++ {
		got, err := h.S.Refresh(ctx, authn.AudiencePublic, tok.Refresh)
		if err != nil || got.Refresh != legit.Refresh {
			t.Fatalf("宽限内第 %d 次应拿到同一枚当前值: %v", i+1, err)
		}
	}
	stolen, err := h.S.Refresh(ctx, authn.AudiencePublic, legit.Refresh)
	if err != nil {
		t.Fatalf("攻击者用当前那一枚轮换: %v", err)
	}
	h.Clock.Advance(31 * time.Second)
	if _, err := h.S.Refresh(ctx, authn.AudiencePublic, legit.Refresh); !errors.Is(err, errSessionInvalid) {
		t.Fatalf("合法用户那枚过了宽限再用应判重放: %v", err)
	}
	reuse := 0
	for _, r := range h.Audit.events {
		if r.ev.Action == "session.refresh_reuse" {
			reuse++
		}
	}
	if reuse != 1 {
		t.Fatalf("refresh_reuse 审计=%d want 1", reuse)
	}
	if _, err := h.S.Refresh(ctx, authn.AudiencePublic, stolen.Refresh); !errors.Is(err, errSessionInvalid) {
		t.Fatalf("会话已吊销，攻击者那枚也应失效: %v", err)
	}
}

// 前端放弃的旧请求晚到：宽限内只把当前那一枚再发一遍、不改状态，浏览器手里那枚照常能用
func TestRefreshLateGraceDoesNotDisturbCurrent(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.7")
	h.Users.addUser("late@example.com", "pass", UserStatusActive)
	tok, err := h.S.Login(ctx, authn.AudiencePublic, "late@example.com", "pass")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	kept, err := h.S.Refresh(ctx, authn.AudiencePublic, tok.Refresh)
	if err != nil {
		t.Fatalf("重试的那次: %v", err)
	}
	h.Clock.Advance(20 * time.Second)
	late, err := h.S.Refresh(ctx, authn.AudiencePublic, tok.Refresh)
	if err != nil || late.Refresh != kept.Refresh {
		t.Fatalf("晚到的旧请求应拿到同一枚: %+v %v", late, err)
	}
	h.Clock.Advance(10 * time.Minute)
	if _, err := h.S.Refresh(ctx, authn.AudiencePublic, kept.Refresh); err != nil {
		t.Fatalf("浏览器保留的那枚应照常可用: %v", err)
	}
	for _, r := range h.Audit.events {
		if r.ev.Action == "session.refresh_reuse" {
			t.Fatal("晚到的旧请求不应记成重放")
		}
	}
}

// 偷到当前那一枚的人连续轮换两次：合法用户手里那枚既不是当前也不是上一代，
// 但确是这条会话签发过的旧代，再出现就判重放、吊销整条会话并留审计，不会只回 401 让人以为自己掉线（宽限内外都一样）。
func TestRefreshDoubleRotateDetectsReuse(t *testing.T) {
	for _, wait := range []time.Duration{0, 31 * time.Second} {
		h := newTestService(t)
		ctx := testCtx("203.0.113.7")
		h.Users.addUser("double@example.com", "pass", UserStatusActive)
		tok, err := h.S.Login(ctx, authn.AudiencePublic, "double@example.com", "pass")
		if err != nil {
			t.Fatalf("login: %v", err)
		}
		first, err := h.S.Refresh(ctx, authn.AudiencePublic, tok.Refresh)
		if err != nil {
			t.Fatalf("攻击者第一次轮换: %v", err)
		}
		second, err := h.S.Refresh(ctx, authn.AudiencePublic, first.Refresh)
		if err != nil {
			t.Fatalf("攻击者第二次轮换: %v", err)
		}
		h.Clock.Advance(wait)
		if _, err := h.S.Refresh(ctx, authn.AudiencePublic, tok.Refresh); !errors.Is(err, errSessionInvalid) {
			t.Fatalf("等 %v：合法用户的旧代应判重放: %v", wait, err)
		}
		reuse := 0
		for _, r := range h.Audit.events {
			if r.ev.Action == "session.refresh_reuse" {
				reuse++
			}
		}
		if reuse != 1 {
			t.Fatalf("等 %v：refresh_reuse 审计=%d want 1", wait, reuse)
		}
		if _, err := h.S.Refresh(ctx, authn.AudiencePublic, second.Refresh); !errors.Is(err, errSessionInvalid) {
			t.Fatalf("等 %v：会话已吊销，攻击者那枚也应失效: %v", wait, err)
		}
	}
}

func TestAdminRefreshRechecksAdmin(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.7")
	a := h.Users.addUser("keep@example.com", "pass", UserStatusActive)
	b := h.Users.addUser("gone@example.com", "pass", UserStatusActive)
	h.Store.addAdmin(a)
	h.Store.addAdmin(b)

	tokA := adminLogin(t, h, ctx, "keep@example.com", "pass")
	tokB := adminLogin(t, h, ctx, "gone@example.com", "pass")
	if _, err := h.S.Refresh(ctx, authn.AudienceAdmin, tokB.Refresh); err != nil {
		t.Fatalf("仍是管理员时 refresh: %v", err)
	}

	// 绕过 RevokeAdmin 直接移出名单，模拟会话吊销漏掉的情形：refresh 也要拒绝并删掉会话
	delete(h.Store.admins, b)
	if _, err := h.S.Refresh(ctx, authn.AudienceAdmin, tokB.Refresh); !errors.Is(err, errSessionInvalid) {
		t.Fatalf("已不是管理员的 refresh 应 401: %v", err)
	}
	if _, err := h.S.Authenticate(ctx, authn.AudienceAdmin, tokB.AccessToken); err == nil {
		t.Fatal("refresh 被拒后会话应已删除")
	}

	// 账号不再 active 同理
	u := h.Users.users[a]
	u.Status = "suspended"
	h.Users.users[a] = u
	if _, err := h.S.Refresh(ctx, authn.AudienceAdmin, tokA.Refresh); !errors.Is(err, errSessionInvalid) {
		t.Fatalf("停用账号的 refresh 应 401: %v", err)
	}
}

func TestRefreshWrongAudience(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.7")
	uid := h.Users.addUser("adm@example.com", "pass", UserStatusActive)
	h.Store.addAdmin(uid)

	tok := adminLogin(t, h, ctx, "adm@example.com", "pass")
	_, err := h.S.Refresh(ctx, authn.AudiencePublic, tok.Refresh)
	if !errors.Is(err, errSessionInvalid) {
		t.Fatalf("跨域 refresh 应 401: %v", err)
	}
}

func TestLogout(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.7")
	h.Users.addUser("out@example.com", "pass", UserStatusActive)

	tok, err := h.S.Login(ctx, authn.AudiencePublic, "out@example.com", "pass")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	p, err := h.S.Authenticate(ctx, authn.AudiencePublic, tok.AccessToken)
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	pctx := authn.With(ctx, p)
	if err := h.S.Logout(pctx, authn.AudiencePublic, tok.Refresh); err != nil {
		t.Fatalf("logout: %v", err)
	}
	_, err = h.S.Authenticate(ctx, authn.AudiencePublic, tok.AccessToken)
	if !errors.Is(err, errSessionInvalid) {
		t.Fatalf("登出后 access 应失效: %v", err)
	}
	if err := h.S.Logout(pctx, authn.AudiencePublic, tok.Refresh); err != nil {
		t.Fatalf("二次 logout 应幂等: %v", err)
	}
	logoutN := 0
	for _, r := range h.Audit.events {
		if r.ev.Action == "user.logout" {
			logoutN++
		}
	}
	if logoutN != 1 {
		t.Fatalf("user.logout 审计=%d want 1", logoutN)
	}
}

func TestAdminIdleTimeout(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.7")
	uid := h.Users.addUser("idle@example.com", "pass", UserStatusActive)
	h.Store.addAdmin(uid)

	tok := adminLogin(t, h, ctx, "idle@example.com", "pass")
	h.Clock.Advance(2*time.Hour + time.Second)

	_, err := h.S.Authenticate(ctx, authn.AudienceAdmin, tok.AccessToken)
	if !errors.Is(err, errSessionInvalid) {
		t.Fatalf("空闲超时后 authenticate 应失败: %v", err)
	}
	_, err = h.S.Refresh(ctx, authn.AudienceAdmin, tok.Refresh)
	if !errors.Is(err, errSessionInvalid) {
		t.Fatalf("空闲超时后 refresh 应失败: %v", err)
	}
}

func TestRevokeUserKeepsCurrent(t *testing.T) {
	h := newTestService(t)
	email := "multi@example.com"
	h.Users.addUser(email, "pass", UserStatusActive)

	ctx1 := testCtx("203.0.113.11")
	ctx2 := testCtx("203.0.113.12")
	tok1, err := h.S.Login(ctx1, authn.AudiencePublic, email, "pass")
	if err != nil {
		t.Fatalf("login1: %v", err)
	}
	tok2, err := h.S.Login(ctx2, authn.AudiencePublic, email, "pass")
	if err != nil {
		t.Fatalf("login2: %v", err)
	}
	p1, err := h.S.Authenticate(ctx1, authn.AudiencePublic, tok1.AccessToken)
	if err != nil {
		t.Fatalf("auth1: %v", err)
	}
	if err := h.S.RevokeUser(ctx1, p1.UserID, p1.SessionID); err != nil {
		t.Fatalf("RevokeUser: %v", err)
	}
	_, err = h.S.Authenticate(ctx1, authn.AudiencePublic, tok1.AccessToken)
	if err != nil {
		t.Fatalf("保留会话应仍有效: %v", err)
	}
	_, err = h.S.Authenticate(ctx2, authn.AudiencePublic, tok2.AccessToken)
	if !errors.Is(err, errSessionInvalid) {
		t.Fatalf("另一会话应失效: %v", err)
	}
}

func TestListAndRevokeSession(t *testing.T) {
	h := newTestService(t)
	email := "lst@example.com"
	h.Users.addUser(email, "pass", UserStatusActive)

	ctxA := testCtx("203.0.113.21")
	ctxB := testCtx("203.0.113.22")
	tokA, _ := h.S.Login(ctxA, authn.AudiencePublic, email, "pass")
	tokB, _ := h.S.Login(ctxB, authn.AudiencePublic, email, "pass")
	pA, _ := h.S.Authenticate(ctxA, authn.AudiencePublic, tokA.AccessToken)
	pB, _ := h.S.Authenticate(ctxB, authn.AudiencePublic, tokB.AccessToken)

	list, err := h.S.ListSessions(authn.With(ctxA, pA))
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("会话数=%d want 2", len(list))
	}
	var currentN int
	for _, s := range list {
		if s.Current {
			currentN++
		}
	}
	if currentN != 1 {
		t.Fatalf("Current 标记=%d want 1", currentN)
	}

	if err := h.S.RevokeSession(authn.With(ctxA, pA), pB.SessionID); err != nil {
		t.Fatalf("revoke other: %v", err)
	}
	_, err = h.S.Authenticate(ctxB, authn.AudiencePublic, tokB.AccessToken)
	if !errors.Is(err, errSessionInvalid) {
		t.Fatalf("被踢会话应失效: %v", err)
	}

	err = h.S.RevokeSession(authn.With(ctxA, pA), pA.SessionID)
	if errs.As(err).Code != errs.ValidationFailed {
		t.Fatalf("踢当前会话应校验错误: %v", err)
	}
}

func TestRefreshRandomSecretDoesNotRevoke(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.7")
	h.Users.addUser("rnd@example.com", "pass", UserStatusActive)
	tok, err := h.S.Login(ctx, authn.AudiencePublic, "rnd@example.com", "pass")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	sid, _, _, ok := parseRefresh(tok.Refresh)
	if !ok {
		t.Fatal("refresh 格式")
	}
	// 只知道 sid（不保密）配一个格式正确的随机值，当前代、旧代、未来代都一样：401，但不吊销、不写重放审计
	for _, gen := range []uint64{0, 1, 7} {
		guess, err := newSecret()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.S.Refresh(ctx, authn.AudiencePublic, formatRefresh(sid, gen, guess)); !errors.Is(err, errSessionInvalid) {
			t.Fatalf("第 %d 代的随机值应 401: %v", gen, err)
		}
	}
	for _, bad := range []string{sid + ".01." + tok.Refresh[len(tok.Refresh)-43:], sid + "." + tok.Refresh[len(tok.Refresh)-43:]} {
		if _, err := h.S.Refresh(ctx, authn.AudiencePublic, bad); !errors.Is(err, errSessionInvalid) {
			t.Fatalf("格式不规范的值应 401: %q %v", bad, err)
		}
	}
	for _, r := range h.Audit.events {
		if r.ev.Action == "session.refresh_reuse" {
			t.Fatal("随机值不应写重放审计")
		}
	}
	if _, err := h.S.Authenticate(ctx, authn.AudiencePublic, tok.AccessToken); err != nil {
		t.Fatalf("会话应仍有效: %v", err)
	}
	if _, err := h.S.Refresh(ctx, authn.AudiencePublic, tok.Refresh); err != nil {
		t.Fatalf("真 refresh 应仍可用: %v", err)
	}
}

func TestAuthenticateUsesSessionAudience(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.7")
	uid := h.Users.addUser("aud@example.com", "pass", UserStatusActive)
	now := h.Clock.Now()

	// 用户端会话，却拿后台签发器签了一枚 access（模拟密钥配错之类的纵深场景）
	rec, _, err := h.S.newSession(ctx, uid, authn.AudiencePublic, []string{amrPassword}, "0", now)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := h.S.sessions.create(ctx, rec, now); err != nil || !ok {
		t.Fatalf("create: ok=%v err=%v", ok, err)
	}
	access, _, err := h.S.issueAccess(authn.AudienceAdmin, uid, rec.ID, rec.AMR, now)
	if err != nil {
		t.Fatal(err)
	}
	p, err := h.S.Authenticate(ctx, authn.AudienceAdmin, access)
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	if p.Audience != authn.AudiencePublic {
		t.Fatalf("主体的域应取会话自己的域，得 %q", p.Audience)
	}
}

// 登出其他设备：保留当前会话、其余用户端会话立即失效，回吊销条数，审计只记条数。
func TestRevokeOtherSessions(t *testing.T) {
	h := newTestService(t)
	email := "others@example.com"
	h.Users.addUser(email, "pass", UserStatusActive)
	var toks []Tokens
	var ctxs []context.Context
	for _, ip := range []string{"203.0.113.31", "203.0.113.32", "203.0.113.33"} {
		ctx := testCtx(ip)
		tok, err := h.S.Login(ctx, authn.AudiencePublic, email, "pass")
		if err != nil {
			t.Fatalf("login %s: %v", ip, err)
		}
		toks, ctxs = append(toks, tok), append(ctxs, ctx)
	}
	pA, err := h.S.Authenticate(ctxs[0], authn.AudiencePublic, toks[0].AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	n, err := h.S.RevokeOtherSessions(authn.With(ctxs[0], pA))
	if err != nil || n != 2 {
		t.Fatalf("应吊销 2 条：n=%d err=%v", n, err)
	}
	if _, err := h.S.Authenticate(ctxs[0], authn.AudiencePublic, toks[0].AccessToken); err != nil {
		t.Fatalf("当前会话应仍有效: %v", err)
	}
	for i := 1; i < 3; i++ {
		if _, err := h.S.Authenticate(ctxs[i], authn.AudiencePublic, toks[i].AccessToken); !errors.Is(err, errSessionInvalid) {
			t.Fatalf("第 %d 条会话应失效: %v", i, err)
		}
	}
	var found bool
	for _, r := range h.Audit.events {
		if r.ev.Action == ActionSessionsRevokedOthers {
			found = r.ev.Data["revoked"] == 2 && r.ev.ResourceID != nil && *r.ev.ResourceID == pA.UserID
		}
	}
	if !found {
		t.Fatal("应写一条 session.revoked_others_by_user 审计，revoked=2")
	}
	// 再点一次：没有别的会话了，回 0
	if n, err := h.S.RevokeOtherSessions(authn.With(ctxs[0], pA)); err != nil || n != 0 {
		t.Fatalf("没有别的会话时应回 0：n=%d err=%v", n, err)
	}
}
