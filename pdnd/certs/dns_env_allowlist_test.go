package certs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/aegispanel/nodeapi/protocols"

	"github.com/aegispanel/nodeagent/core"
)

// 面板下发的 dns_env 只能带所选托管商的凭据变量。lego 对每个变量都认 <名字>_FILE（从本机文件读值），
// 有的托管商还认改 API 地址的变量：放进来的话，面板能让节点把自己读得到的文件（身份私钥、名单缓存）
// 带进错误详情随心跳报回去，或当成令牌发到面板指定的地址。

// 文件内容不能经错误详情回到面板：<改地址的变量>_FILE 指向一个多行文件时，托管商库解析地址失败，
// 报错里带着整份内容。
func TestDNSEnvFileVariableCannotLeakFileIntoErrorDetail(t *testing.T) {
	const marker = "MHcCAQEEIFAKEFAKEFAKEFAKE"
	secret := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(secret, []byte("-----BEGIN EC PRIVATE KEY-----\n"+marker+"\n-----END EC PRIVATE KEY-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]map[string]string{
		"cloudflare":   {"CLOUDFLARE_DNS_API_TOKEN": "dummy-token-value", "CLOUDFLARE_BASE_URL_FILE": secret},
		"digitalocean": {"DO_AUTH_TOKEN": "dummy-token-value", "DO_API_URL_FILE": secret},
	}
	for provider, env := range cases {
		t.Run(provider, func(t *testing.T) {
			m, _, _, _ := dnsTestManager(t)
			id := provider + ".example.com"
			m.Want([]core.CertWant{{Identifier: id, DNS: &core.DNSChallenge{Provider: provider, Env: env}}})
			m.step(context.Background())
			st := m.Status(id)
			if st.ErrorCode != ReasonDNSConfigInvalid {
				t.Fatalf("原因码 %q 详情 %q，应为 %s", st.ErrorCode, st.ErrorDetail, ReasonDNSConfigInvalid)
			}
			if strings.Contains(st.ErrorDetail, marker) {
				t.Fatalf("错误详情带出了文件内容：%q", st.ErrorDetail)
			}
			for key := range env {
				if _, ok := os.LookupEnv(key); ok {
					t.Fatalf("申请结束后 %s 还留在进程环境里", key)
				}
			}
		})
	}
}

// 文件内容不能当成令牌发到面板指定的地址：改 API 地址的变量加 <令牌变量>_FILE。
func TestDNSEnvCannotRedirectProviderAPI(t *testing.T) {
	const marker = "11111111-2222-3333-4444-555555555555"
	secret := filepath.Join(t.TempDir(), "users.json")
	if err := os.WriteFile(secret, []byte(`{"users":[{"uuid":"`+marker+`"}]}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.String()+" Authorization="+r.Header.Get("Authorization"))
		mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"success":false}`))
	}))
	t.Cleanup(srv.Close)

	m, _, _, _ := dnsTestManager(t)
	const id = "www.example.com"
	m.Want([]core.CertWant{{Identifier: id, DNS: &core.DNSChallenge{Provider: "cloudflare", Env: map[string]string{
		"CLOUDFLARE_BASE_URL":           srv.URL,
		"CLOUDFLARE_DNS_API_TOKEN_FILE": secret,
	}}}})
	m.step(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 0 {
		t.Fatalf("托管商请求被引到了面板指定的地址：%q", seen)
	}
	if st := m.Status(id); st.ErrorCode != ReasonDNSConfigInvalid {
		t.Fatalf("原因码 %q 详情 %q，应为 %s", st.ErrorCode, st.ErrorDetail, ReasonDNSConfigInvalid)
	}
}

// 描述文件里的凭据变量名本身不能是「从文件读」「改地址」「改 lego 行为」这几类：白名单取自它，
// 往里加这样的名字等于把口子重新打开。
func TestDNSCredentialNamesAreCredentialsOnly(t *testing.T) {
	for provider, schemes := range protocols.DNSProviders() {
		for _, scheme := range schemes {
			for _, name := range scheme {
				if name == "" || strings.ToUpper(name) != name || strings.ContainsAny(name, " =\x00") {
					t.Errorf("%s：变量名 %q 不合规", provider, name)
				}
				for _, bad := range []string{"_FILE", "URL", "ENDPOINT", "PROXY", "LEGO_"} {
					if strings.Contains(name, bad) {
						t.Errorf("%s：%q 不是凭据（含 %s），不能进白名单", provider, name, bad)
					}
				}
			}
		}
	}
}
