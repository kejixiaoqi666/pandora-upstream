package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
)

// HTTPTarget 是一个从外面打的页面或接口。Status 缺省 200；Contains 非空时正文里必须有它。
type HTTPTarget struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Status   int    `json:"status"`
	Contains string `json:"contains"`
}

// SubTarget 是一条带运维令牌去拉的订阅。缺省拉探测账号的订阅链接（secret WATCH_PROBE_SUB_URL）；
// Host 非空时把链接的主机换成它，用来逐个订阅域名各拉一次。URL 非空时直接用它（链接里有令牌，只放在 secret 里）。
type SubTarget struct {
	Name string `json:"name"`
	Host string `json:"host"`
	URL  string `json:"url"`
}

// fileConfig 是 secret WATCH_CONFIG 的 JSON 形状，见 README。
type fileConfig struct {
	HTTP             []HTTPTarget `json:"http"`
	Subscriptions    []SubTarget  `json:"subscriptions"`
	NodeSubscription string       `json:"node_subscription"`
	NodeTestURL      string       `json:"node_test_url"`
	// NodeInclude 非空时只测名字含其中任一词的节点；NodeExclude 去掉名字含其中任一词的（先 include 后 exclude）。
	// 筛掉的节点完全不连，用来去掉从探测站这个位置本来就连不到的线路（国内入口、只有 IPv6 的）
	NodeInclude []string `json:"node_include"`
	NodeExclude []string `json:"node_exclude"`
}

func nodeMatches(name string, words []string) bool {
	for _, w := range words {
		if w != "" && strings.Contains(name, w) {
			return true
		}
	}
	return false
}

// wantNode 按 node_include、node_exclude 判这个节点测不测。
func (c *Config) wantNode(name string) bool {
	if len(c.NodeInclude) > 0 && !nodeMatches(name, c.NodeInclude) {
		return false
	}
	return !nodeMatches(name, c.NodeExclude)
}

// configuredKeys 是配置里还在的页面、证书、订阅、webhook 检查；状态里别的同类项（配置删掉的）启动时清掉。
func (c *Config) configuredKeys() map[string]bool {
	keep := map[string]bool{}
	for _, h := range c.hooks() {
		keep[h.Key] = true
	}
	if c.DispatchToken != "" {
		keep["dispatch"] = true
	}
	for _, t := range c.HTTP {
		keep["http:"+t.Name], keep["cert:"+t.Name] = true, true
	}
	for _, s := range c.Subscriptions {
		keep["sub:"+s.Name] = true
	}
	return keep
}

// Config 是监控进程的全部输入：WATCH_CONFIG 加几个单独的 secret 与环境变量。
type Config struct {
	fileConfig
	OpsToken       string // 拉订阅与打面板时带的 X-Pandora-Ops
	ProbeSubURL    string // 探测账号的订阅链接
	HeartbeatBase  string // 心跳接收应用的地址（公开应用），如 https://watch-hb--ns.onamp.dev
	HeartbeatToken string
	ControlURL     string // 判断探测站自己能不能出网
	TGToken        string
	TGChat         string
	WebhookURL     string // Amp 插件 webhook（值班线程）
	WebhookSecret  string // 给 webhook 正文签 HMAC-SHA256
	HandoffURL     string // 交升级入口的插件 webhook（GitHub Actions 推交接用），只做体检
	HandoffSecret  string // 交升级入口的 HMAC 密钥（X-Release-Signature）
	StatusURL      string // 本应用的地址，写进告警
	DataDir        string
	Mihomo         string
	ReleaseRepo    string // 发版兜底读哪个仓库的 release-watch.yml（owner/name）；空的不读
	DispatchToken  string // 定时触发 auto-release.yml、release-watch.yml 的 GitHub token（只给 ReleaseRepo 的 Actions: write）；空的不触发
	GitHubAPI      string // GitHub API 地址，缺省 https://api.github.com（测试换成本地）
}

var repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func env(k string) string { return strings.TrimSpace(os.Getenv(k)) }

func loadConfig() (*Config, error) {
	c := &Config{
		OpsToken:       env("WATCH_OPS_TOKEN"),
		ProbeSubURL:    env("WATCH_PROBE_SUB_URL"),
		HeartbeatBase:  strings.TrimRight(env("WATCH_HB_BASE"), "/"),
		HeartbeatToken: env("WATCH_HEARTBEAT_TOKEN"),
		ControlURL:     env("WATCH_CONTROL_URL"),
		TGToken:        env("WATCH_TG_TOKEN"),
		TGChat:         env("WATCH_TG_CHAT"),
		WebhookURL:     env("WATCH_AMP_WEBHOOK_URL"),
		WebhookSecret:  env("WATCH_AMP_WEBHOOK_SECRET"),
		HandoffURL:     env("WATCH_HANDOFF_URL"),
		HandoffSecret:  env("WATCH_HANDOFF_SECRET"),
		StatusURL:      env("AMP_DEPLOYMENT_URL"),
		DataDir:        env("AMP_DEPLOYMENT_DATA_DIRECTORY"),
		Mihomo:         env("WATCH_MIHOMO"),
		ReleaseRepo:    env("WATCH_RELEASE_REPO"),
		DispatchToken:  env("WATCH_DISPATCH_TOKEN"),
		GitHubAPI:      "https://api.github.com",
	}
	if c.ControlURL == "" {
		c.ControlURL = "https://www.gstatic.com/generate_204"
	}
	if c.DataDir == "" {
		c.DataDir = "data"
	}
	if c.Mihomo == "" {
		c.Mihomo = "bin/mihomo"
	}
	raw := env("WATCH_CONFIG")
	if raw == "" {
		return nil, errors.New("没有 WATCH_CONFIG")
	}
	if err := json.Unmarshal([]byte(raw), &c.fileConfig); err != nil {
		return nil, fmt.Errorf("WATCH_CONFIG 不是合法 JSON：%w", err)
	}
	return c, c.validate()
}

func (c *Config) validate() error {
	if c.ReleaseRepo != "" && !repoName.MatchString(c.ReleaseRepo) {
		return fmt.Errorf("WATCH_RELEASE_REPO 要写成 owner/name：%q", c.ReleaseRepo)
	}
	if c.DispatchToken != "" && c.ReleaseRepo == "" {
		return errors.New("配了 WATCH_DISPATCH_TOKEN 却没有 WATCH_RELEASE_REPO：不知道触发哪个仓库")
	}
	if (c.HandoffURL == "") != (c.HandoffSecret == "") {
		return errors.New("WATCH_HANDOFF_URL 与 WATCH_HANDOFF_SECRET 要一起配")
	}
	if c.HandoffURL != "" && !validURL(c.HandoffURL) {
		return errors.New("WATCH_HANDOFF_URL 不是 http(s) 地址")
	}
	seen := map[string]bool{}
	name := func(kind, n string) error {
		if n == "" {
			return fmt.Errorf("%s 有一项没有 name", kind)
		}
		if seen[kind+n] {
			return fmt.Errorf("%s 的 name 重复：%s", kind, n)
		}
		seen[kind+n] = true
		return nil
	}
	for i := range c.HTTP {
		t := &c.HTTP[i]
		if err := name("http", t.Name); err != nil {
			return err
		}
		if !validURL(t.URL) {
			return fmt.Errorf("http %s 的 url 不是 http(s) 地址", t.Name)
		}
		if t.Status == 0 {
			t.Status = 200
		}
	}
	for i := range c.Subscriptions {
		s := &c.Subscriptions[i]
		if err := name("sub", s.Name); err != nil {
			return err
		}
		if s.URL == "" {
			if !validURL(c.ProbeSubURL) {
				return fmt.Errorf("订阅 %s 没有 url，WATCH_PROBE_SUB_URL 也不是 http(s) 地址", s.Name)
			}
			u, _ := url.Parse(c.ProbeSubURL)
			if s.Host != "" {
				u.Host = s.Host
			}
			s.URL = u.String()
		}
		if !validURL(s.URL) {
			return fmt.Errorf("订阅 %s 的地址不是 http(s) 地址", s.Name)
		}
	}
	if c.NodeSubscription != "" && !seen["sub"+c.NodeSubscription] {
		return fmt.Errorf("node_subscription %q 不在 subscriptions 里", c.NodeSubscription)
	}
	if c.NodeTestURL == "" {
		c.NodeTestURL = "https://www.gstatic.com/generate_204"
	}
	if len(c.Subscriptions) > 0 && len(c.OpsToken) < 32 {
		return errors.New("配了订阅却没有 WATCH_OPS_TOKEN（至少 32 字节）：不带运维令牌的拉取会被面板风控记成异常")
	}
	if c.HeartbeatBase != "" && len(c.HeartbeatToken) < 32 {
		return errors.New("配了 WATCH_HB_BASE 却没有 WATCH_HEARTBEAT_TOKEN（至少 32 字节）")
	}
	return nil
}

func validURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

// secrets 是要从任何对外文字（告警、状态页）里抹掉的值：订阅链接、令牌。
func (c *Config) secrets() []string {
	out := []string{c.OpsToken, c.HeartbeatToken, c.TGToken, c.WebhookURL, c.WebhookSecret, c.HandoffURL, c.HandoffSecret, c.ProbeSubURL, c.DispatchToken}
	for _, s := range c.Subscriptions {
		out = append(out, s.URL)
		if u, err := url.Parse(s.URL); err == nil {
			out = append(out, u.Path)
			for _, seg := range strings.Split(u.Path, "/") {
				if len(seg) >= 16 { // 订阅令牌单独出现时也抹
					out = append(out, seg)
				}
			}
		}
	}
	return out
}
