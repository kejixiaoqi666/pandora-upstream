package certs

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/go-acme/lego/v5/challenge"
	"github.com/go-acme/lego/v5/providers/dns/alidns"
	"github.com/go-acme/lego/v5/providers/dns/bunny"
	"github.com/go-acme/lego/v5/providers/dns/cloudflare"
	"github.com/go-acme/lego/v5/providers/dns/desec"
	"github.com/go-acme/lego/v5/providers/dns/digitalocean"
	"github.com/go-acme/lego/v5/providers/dns/duckdns"
	"github.com/go-acme/lego/v5/providers/dns/gandi"
	"github.com/go-acme/lego/v5/providers/dns/godaddy"
	"github.com/go-acme/lego/v5/providers/dns/hetzner"
	"github.com/go-acme/lego/v5/providers/dns/namecheap"
	"github.com/go-acme/lego/v5/providers/dns/namesilo"
	"github.com/go-acme/lego/v5/providers/dns/netlify"
	"github.com/go-acme/lego/v5/providers/dns/ovh"
	"github.com/go-acme/lego/v5/providers/dns/porkbun"
	"github.com/go-acme/lego/v5/providers/dns/tencentcloud"
	"github.com/go-acme/lego/v5/providers/dns/vultr"

	"github.com/aegispanel/nodeagent/core"
)

// DNS-01 支持的托管商：每家的凭据环境变量名见 lego 文档（https://go-acme.github.io/lego/dns/<名字>/）。
// 带整套云 SDK 的 Route 53、Azure DNS、Google Cloud DNS、华为云、Linode 不在名单里（2026-11-03 删，二进制小 15 MB，线上没有节点用）：
// 要用时走面板代写 TXT 记录的中转，不再把 SDK 链进节点。
// 这份名单的键必须与 nodeapi/protocols/protocols.json 的 dns_providers 一致（dnsproviders_names_test.go 检查）。
var dnsProviders = map[string]func() (challenge.Provider, error){
	"alidns":       dnsCtor(alidns.NewDNSProvider),
	"bunny":        dnsCtor(bunny.NewDNSProvider),
	"cloudflare":   dnsCtor(cloudflare.NewDNSProvider),
	"desec":        dnsCtor(desec.NewDNSProvider),
	"digitalocean": dnsCtor(digitalocean.NewDNSProvider),
	"duckdns":      dnsCtor(duckdns.NewDNSProvider),
	"gandi":        dnsCtor(gandi.NewDNSProvider),
	"godaddy":      dnsCtor(godaddy.NewDNSProvider),
	"hetzner":      dnsCtor(hetzner.NewDNSProvider),
	"namecheap":    dnsCtor(namecheap.NewDNSProvider),
	"namesilo":     dnsCtor(namesilo.NewDNSProvider),
	"netlify":      dnsCtor(netlify.NewDNSProvider),
	"ovh":          dnsCtor(ovh.NewDNSProvider),
	"porkbun":      dnsCtor(porkbun.NewDNSProvider),
	"tencentcloud": dnsCtor(tencentcloud.NewDNSProvider),
	"vultr":        dnsCtor(vultr.NewDNSProvider),
}

// dnsAliases 是常见的别名（xboard-node 的写法），只在节点端认；面板下发的一律是上面的正名。
var dnsAliases = map[string]string{
	"cf": "cloudflare", "aliyun": "alidns", "tencent": "tencentcloud", "do": "digitalocean",
}

func dnsCtor[P challenge.Provider](f func() (P, error)) func() (challenge.Provider, error) {
	return func() (challenge.Provider, error) {
		p, err := f()
		if err != nil {
			return nil, err
		}
		return p, nil
	}
}

// dnsEnvKey 是允许的凭据变量名：大写字母开头，大写字母、数字、下划线。
var dnsEnvKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// dnsEnvDenied 是不许经凭据字段改写的进程级变量：改它们会改变节点进程自己的行为（动态库、代理、证书信任、路径），
// 不是 DNS 托管商的凭据。
func dnsEnvDenied(key string) bool {
	switch key {
	case "PATH", "HOME", "USER", "SHELL", "TMPDIR", "TZ", "IFS", "GODEBUG", "GOMAXPROCS", "GOGC", "GOMEMLIMIT":
		return true
	}
	for _, prefix := range []string{"LD_", "DYLD_", "SSL_", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "REQUESTS_", "CURL_", "XDG_"} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// canonicalDNSProvider 把名字规整成正名；不认识返回 ""。
func canonicalDNSProvider(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if canonical, ok := dnsAliases[name]; ok {
		name = canonical
	}
	if _, ok := dnsProviders[name]; ok {
		return name
	}
	return ""
}

// DNSProviderNames 返回这个二进制里真能用的托管商正名（排序）；瘦身构建里不含带云 SDK 的那几家。
func DNSProviderNames() []string {
	names := make([]string, 0, len(dnsProviders))
	for name := range dnsProviders {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// dnsEnvMu 串行化「临时改环境变量」：托管商 SDK 从进程环境读凭据，而同一时刻只能有一份凭据生效。
// 申请本来就只在 Manager 的单个 goroutine 里一件件办，这把锁是兜底。
var dnsEnvMu sync.Mutex

// withDNSEnv 在 fn 执行期间把 env 设进进程环境，结束后还原（原来没有的删掉）。
// 键不合规或在黑名单里直接返回错误，一个也不设。
func withDNSEnv(env map[string]string, fn func() error) error {
	for key := range env {
		if !dnsEnvKey.MatchString(key) || dnsEnvDenied(key) {
			return &issueError{code: ReasonDNSConfigInvalid, err: fmt.Errorf("凭据变量名 %q 不合规", key)}
		}
	}
	dnsEnvMu.Lock()
	defer dnsEnvMu.Unlock()
	old := make(map[string]savedEnv, len(env))
	for key, value := range env {
		prev, had := os.LookupEnv(key)
		old[key] = savedEnv{prev, had}
		if err := os.Setenv(key, value); err != nil {
			restoreDNSEnv(old)
			return err
		}
	}
	defer restoreDNSEnv(old)
	return fn()
}

// savedEnv 是一个环境变量改写前的样子，had 为假表示原来没有。
type savedEnv struct {
	value string
	had   bool
}

func restoreDNSEnv(old map[string]savedEnv) {
	for key, prev := range old {
		if prev.had {
			_ = os.Setenv(key, prev.value)
		} else {
			_ = os.Unsetenv(key)
		}
	}
}

// newDNSProvider 按名字和凭据建托管商，调用方必须已在 withDNSEnv 里。
// 名字不认识、缺凭据都归 ReasonDNSConfigInvalid（改配置才能好，不是临时故障）。
func newDNSProvider(dns *core.DNSChallenge) (challenge.Provider, error) {
	if dns == nil {
		return nil, &issueError{code: ReasonDNSConfigInvalid, err: errors.New("没有 DNS 托管商配置")}
	}
	name := canonicalDNSProvider(dns.Provider)
	if name == "" {
		return nil, &issueError{code: ReasonDNSConfigInvalid, err: fmt.Errorf("不支持的 DNS 托管商 %q", dns.Provider)}
	}
	provider, err := dnsProviders[name]()
	if err != nil {
		return nil, &issueError{code: ReasonDNSConfigInvalid, err: fmt.Errorf("%s：%w", name, err)}
	}
	return provider, nil
}
