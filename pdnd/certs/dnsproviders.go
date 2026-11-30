package certs

import (
	"fmt"
	"os"
	"slices"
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

	"github.com/aegispanel/nodeapi/protocols"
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

// dnsCredentials 是每家托管商的凭据方案（正名 → 几套变量名，齐备其中一套即可），取自 nodeapi/protocols 的描述文件。
// 面板下发的 dns_env 只能带所选托管商在这里列出的变量名，别的一律不设进进程环境：托管商库（lego）对每个变量都认
// <名字>_FILE（从本机文件读值），有的还认改 API 地址的变量，放进来等于让面板读节点上的文件。
var dnsCredentials = protocols.DNSProviders()

// dnsEnvAllowed 报告 key 是不是 provider（正名）的凭据变量。
func dnsEnvAllowed(provider, key string) bool {
	for _, scheme := range dnsCredentials[provider] {
		if slices.Contains(scheme, key) {
			return true
		}
	}
	return false
}

// dnsCredentialHint 把 provider 的凭据方案写成一句话，给配置无效的错误详情用。
func dnsCredentialHint(provider string) string {
	schemes := make([]string, 0, len(dnsCredentials[provider]))
	for _, scheme := range dnsCredentials[provider] {
		schemes = append(schemes, strings.Join(scheme, " + "))
	}
	return strings.Join(schemes, "，或 ")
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

// withDNSEnv 在 fn 执行期间把 env 设进进程环境，结束后还原（原来没有的删掉）。provider 是托管商正名。
// 有一个键不是这家托管商的凭据变量就返回错误，一个也不设。
func withDNSEnv(provider string, env map[string]string, fn func() error) error {
	for key := range env {
		if !dnsEnvAllowed(provider, key) {
			return &issueError{code: ReasonDNSConfigInvalid, err: fmt.Errorf("%q 不是 %s 的凭据变量（只收：%s）", key, provider, dnsCredentialHint(provider))}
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

// newDNSProvider 按正名建托管商，调用方必须已在 withDNSEnv 里。建不出来（缺凭据、凭据格式不对）归
// ReasonDNSConfigInvalid：改配置才能好，不是临时故障。详情不带托管商库的原始报错：那段文本会原样回显它读到的值，
// 而详情要进日志、随心跳报给面板。
func newDNSProvider(name string) (challenge.Provider, error) {
	provider, err := dnsProviders[name]()
	if err != nil {
		return nil, &issueError{code: ReasonDNSConfigInvalid, err: fmt.Errorf("%s 的凭据不完整或不被接受（要其中一套：%s）", name, dnsCredentialHint(name))}
	}
	return provider, nil
}
