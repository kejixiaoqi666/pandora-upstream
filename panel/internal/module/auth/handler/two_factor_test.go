package handler

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/auth/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 开了两步验证：第一步只回凭证、不种 cookie；第二步按入口传 audience，码对才种 cookie，码错不种。
func TestLoginSecondFactorShape(t *testing.T) {
	uid := uuid.MustParse("33333333-3333-4333-8333-333333333333")
	for _, aud := range []string{authn.AudiencePublic, authn.AudienceAdmin} {
		var gotAud, gotChallenge, gotCode string
		fake := &fakeAuth{
			loginOut: service.Tokens{UserID: uid, SecondFactor: "tf-challenge", SecondFactorExpiresIn: 300},
			secondFactor: func(a, challenge, code string) (service.Tokens, error) {
				gotAud, gotChallenge, gotCode = a, challenge, code
				if code != "246810" {
					return service.Tokens{}, errs.Invalid(map[string]string{"code": "动态码不正确或已用过"})
				}
				return service.Tokens{AccessToken: "at", ExpiresIn: 900, UserID: uid, Refresh: "sid.s", RefreshExpires: time.Now().Add(time.Hour)}, nil
			},
		}
		e := newEngine(fake, aud)

		rec := doJSON(e, http.MethodPost, "/v1/auth/login", `{"email":"u@example.com","password":"p"}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d body %s", aud, rec.Code, rec.Body.String())
		}
		m := assertKeys(t, rec.Body.Bytes(), "two_factor_required", "challenge", "expires_in")
		if string(m["two_factor_required"]) != "true" || string(m["challenge"]) != `"tf-challenge"` || string(m["expires_in"]) != "300" {
			t.Fatalf("%s: body %s", aud, rec.Body.String())
		}
		if findSetCookie(rec, cookieName(aud)) != nil {
			t.Fatalf("%s: 第一步不该种 refresh cookie", aud)
		}

		rec = doJSON(e, http.MethodPost, "/v1/auth/login/second-factor", `{"challenge":"tf-challenge","code":"000000"}`, nil)
		if rec.Code != http.StatusUnprocessableEntity || findSetCookie(rec, cookieName(aud)) != nil {
			t.Fatalf("%s: 错码 status %d", aud, rec.Code)
		}

		rec = doJSON(e, http.MethodPost, "/v1/auth/login/second-factor", `{"challenge":"tf-challenge","code":"246810"}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d body %s", aud, rec.Code, rec.Body.String())
		}
		assertKeys(t, rec.Body.Bytes(), "access_token", "token_type", "expires_in", "user_id")
		if gotAud != aud || gotChallenge != "tf-challenge" || gotCode != "246810" {
			t.Fatalf("%s: 传给 service 的 %q %q %q", aud, gotAud, gotChallenge, gotCode)
		}
		if findSetCookie(rec, cookieName(aud)) == nil {
			t.Fatalf("%s: 第二步通过应种 refresh cookie", aud)
		}
	}
}

func TestSecondFactorValidation(t *testing.T) {
	e := newEngine(&fakeAuth{}, authn.AudiencePublic)
	for _, body := range []string{`{"challenge":"x"}`, `{"code":"123456"}`, `{"challenge":"x","code":""}`} {
		if rec := doJSON(e, http.MethodPost, "/v1/auth/login/second-factor", body, nil); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: status %d", body, rec.Code)
		}
	}
}
