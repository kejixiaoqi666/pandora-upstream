package handler

import (
	"encoding/json"
	"os"
	"testing"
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
