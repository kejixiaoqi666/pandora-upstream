package handler

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/authn"
)

// 令牌写请求的正文：任何一层有非空的密钥类字段就拒；空值（清空、不改）与只是名字里带这些词的字段放过。
func TestCarriesSecret(t *testing.T) {
	cases := []struct {
		body string
		want bool
	}{
		{`{"smtp":{"host":"x","password":"hunter2"}}`, true},
		{`{"items":[{"name":"a"},{"api_key":"k"}]}`, true},
		{`{"Private_Key":"pem"}`, true},
		{"{\"pa\u017f\u017fword\":\"x\"}", true}, // ſ（U+017F）：encoding/json 当 s 绑进 password
		{"{\"api_\u212aey\":\"x\"}", true},       // K（开尔文符号）当 k
		{`{"smtp":{"password":""},"token":null,"secret":false,"key":[]}`, false},
		{`{"keyword":"vpn","token_count":3,"monkey":"x"}`, false},
		{`["password"]`, false},
	}
	for _, c := range cases {
		var v any
		if err := json.Unmarshal([]byte(c.body), &v); err != nil {
			t.Fatal(err)
		}
		if got := carriesSecret(v); got != c.want {
			t.Errorf("%s：得 %v，应 %v", c.body, got, c.want)
		}
	}
}

// 密钥字段的认法与 prod-admin skill 的 routes.json 是同一条，那边改了这边跟上。
func TestAPITokenSecretFieldMatchesAdminOp(t *testing.T) {
	raw, err := os.ReadFile("../../../../../.agents/skills/prod-admin/routes.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		SecretField string `json:"secret_field"`
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	if got := apiTokenSecretFieldPattern; got != table.SecretField {
		t.Errorf("密钥字段正则 %q 与 routes.json 的 %q 不一致", got, table.SecretField)
	}
}

// 客服令牌是放行名单：只能读一张工单；不认识的范围什么都不能调（旧数据、手改库都不会变成只读）。
func TestAPITokenAllowed(t *testing.T) {
	cases := []struct {
		scope, method, route string
		want                 bool
	}{
		{authn.ScopeSupport, "GET", "/tickets/:id", true},
		{authn.ScopeSupport, "GET", "/tickets", true},
		{authn.ScopeSupport, "GET", "/tickets/:id/attachments/:aid", false},
		{authn.ScopeSupport, "POST", "/tickets/:id/reply", true},
		{authn.ScopeSupport, "POST", "/tickets/:id/status", true},
		{authn.ScopeSupport, "POST", "/tickets/escalate", false},
		{authn.ScopeSupport, "PATCH", "/tickets/:id/messages/:message_id", false},
		{authn.ScopeSupport, "GET", "/users", false},
		{authn.ScopeSupport, "GET", "/users/:id", false},
		{authn.ScopeSupport, "POST", "/users/:id/balance", false},
		{authn.ScopeSupport, "POST", "/users/bulk/preview", false},
		{authn.ScopeRead, "GET", "/users/:id", true},
		{authn.ScopeRead, "POST", "/users/bulk/preview", true},
		{authn.ScopeRead, "POST", "/users/:id/balance", false},
		{authn.ScopeWrite, "POST", "/users/:id/balance", true},
		{authn.ScopeWrite, "POST", "/doh-keys", false},
		{"", "GET", "/tickets/:id", false},
		{"other", "GET", "/tickets/:id", false},
	}
	for _, c := range cases {
		if got := APITokenAllowed(c.scope, c.method, c.route); got != c.want {
			t.Errorf("%q %s %s：得 %v，应 %v", c.scope, c.method, c.route, got, c.want)
		}
	}
}
