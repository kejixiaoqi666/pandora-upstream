package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 32 字节密钥的 base64
const testMasterKeyB64 = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

func setMinimalValidEnv(t *testing.T) {
	t.Setenv("PANDORA_ENV", "development")
	t.Setenv("PANDORA_DATABASE_URL", "postgres://u:p@127.0.0.1:5432/db")
	t.Setenv("PANDORA_REDIS_URL", "redis://127.0.0.1:6379/0")
	t.Setenv("PANDORA_SECRETS_MASTER_KEY", testMasterKeyB64)
	t.Setenv("PANDORA_AUTH_PUBLIC_JWT_SECRET", strings.Repeat("a", 32))
	t.Setenv("PANDORA_AUTH_ADMIN_JWT_SECRET", strings.Repeat("b", 32))
}

func TestLoadFromEnvOnly(t *testing.T) {
	setMinimalValidEnv(t)
	t.Setenv("PANDORA_HTTP_PUBLIC_ADDR", "127.0.0.1:7777")
	t.Setenv("PANDORA_AUTH_ACCESS_TTL", "10m")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.HTTP.Public.Addr != "127.0.0.1:7777" {
		t.Fatalf("public addr: got %q", cfg.HTTP.Public.Addr)
	}
	if cfg.Auth.AccessTTL != 10*time.Minute {
		t.Fatalf("access_ttl: got %v", cfg.Auth.AccessTTL)
	}
}

func TestSecretInConfigFileRejected(t *testing.T) {
	setMinimalValidEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yaml")
	content := "database:\n  url: postgres://bad@localhost/db\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error for secret in config file")
	}
	if !strings.Contains(err.Error(), "database.url") || !strings.Contains(err.Error(), "不能写在配置文件里") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestSecretFromFileOK(t *testing.T) {
	dir := t.TempDir()
	mkPath := filepath.Join(dir, "mk")
	if err := os.WriteFile(mkPath, []byte(testMasterKeyB64), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PANDORA_SECRETS_MASTER_KEY_FILE", mkPath)
	// 环境变量优先于 *_FILE（resolveSecret）：导进了 dev/.env 的 shell 里带着另一把主密钥，先清掉，结束时由 t.Setenv 还原。
	t.Setenv("PANDORA_SECRETS_MASTER_KEY", "")
	_ = os.Unsetenv("PANDORA_SECRETS_MASTER_KEY")
	t.Setenv("PANDORA_ENV", "development")
	t.Setenv("PANDORA_DATABASE_URL", "postgres://u:p@127.0.0.1/db")
	t.Setenv("PANDORA_REDIS_URL", "redis://127.0.0.1/0")
	t.Setenv("PANDORA_AUTH_PUBLIC_JWT_SECRET", strings.Repeat("a", 32))
	t.Setenv("PANDORA_AUTH_ADMIN_JWT_SECRET", strings.Repeat("b", 32))

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Secrets.MasterKey.Reveal() != testMasterKeyB64 {
		t.Fatalf("master key mismatch")
	}
}

func TestSecretFilePermTooOpen(t *testing.T) {
	dir := t.TempDir()
	mkPath := filepath.Join(dir, "mk")
	if err := os.WriteFile(mkPath, []byte(testMasterKeyB64), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PANDORA_ENV", "development")
	t.Setenv("PANDORA_DATABASE_URL", "postgres://u:p@127.0.0.1:5432/db")
	t.Setenv("PANDORA_REDIS_URL", "redis://127.0.0.1:6379/0")
	t.Setenv("PANDORA_AUTH_PUBLIC_JWT_SECRET", strings.Repeat("a", 32))
	t.Setenv("PANDORA_AUTH_ADMIN_JWT_SECRET", strings.Repeat("b", 32))
	t.Setenv("PANDORA_SECRETS_MASTER_KEY_FILE", mkPath)
	if prev, had := os.LookupEnv("PANDORA_SECRETS_MASTER_KEY"); had {
		os.Unsetenv("PANDORA_SECRETS_MASTER_KEY")
		t.Cleanup(func() { _ = os.Setenv("PANDORA_SECRETS_MASTER_KEY", prev) })
	} else {
		t.Cleanup(func() { os.Unsetenv("PANDORA_SECRETS_MASTER_KEY") })
	}

	_, err := Load("")
	if err == nil {
		t.Fatal("expected permission error")
	}
	if !strings.Contains(err.Error(), "权限过宽") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateJWTSameSecret(t *testing.T) {
	setMinimalValidEnv(t)
	same := strings.Repeat("x", 32)
	t.Setenv("PANDORA_AUTH_PUBLIC_JWT_SECRET", same)
	t.Setenv("PANDORA_AUTH_ADMIN_JWT_SECRET", same)
	_, err := Load("")
	if err == nil {
		t.Fatal("expected validation error")
	}
	if !strings.Contains(err.Error(), "不能相同") {
		t.Fatalf("unexpected: %v", err)
	}
}

func TestValidateMasterKeyTooShort(t *testing.T) {
	setMinimalValidEnv(t)
	t.Setenv("PANDORA_SECRETS_MASTER_KEY", base64Short())
	_, err := Load("")
	if err == nil {
		t.Fatal("expected validation error")
	}
	if !strings.Contains(err.Error(), "master_key") {
		t.Fatalf("unexpected: %v", err)
	}
}

// 运维令牌可选：不配为空、配了只认环境变量且至少 32 字节。
func TestOpsToken(t *testing.T) {
	setMinimalValidEnv(t)
	cfg, err := Load("")
	if err != nil || cfg.Secrets.OpsToken.Reveal() != "" {
		t.Fatalf("不配运维令牌应能启动且为空：%v", err)
	}
	t.Setenv("PANDORA_SECRETS_OPS_TOKEN", strings.Repeat("o", 31))
	if _, err := Load(""); err == nil || !strings.Contains(err.Error(), "ops_token") {
		t.Fatalf("短于 32 字节应拒绝：%v", err)
	}
	t.Setenv("PANDORA_SECRETS_OPS_TOKEN", strings.Repeat("o", 32))
	cfg, err = Load("")
	if err != nil || cfg.Secrets.OpsToken.Reveal() != strings.Repeat("o", 32) {
		t.Fatalf("32 字节应接受：%v", err)
	}
}

func base64Short() string {
	return "YWJj" // "abc"
}

func TestValidatePprofNotLoopback(t *testing.T) {
	setMinimalValidEnv(t)
	t.Setenv("PANDORA_HTTP_PUBLIC_PPROF_ADDR", "0.0.0.0:6060")
	_, err := Load("")
	if err == nil {
		t.Fatal("expected validation error")
	}
	if !strings.Contains(err.Error(), "回环") {
		t.Fatalf("unexpected: %v", err)
	}
}

func TestValidateProductionHTTPSBaseURL(t *testing.T) {
	setMinimalValidEnv(t)
	t.Setenv("PANDORA_ENV", "production")
	t.Setenv("PANDORA_PUBLIC_BASE_URL", "http://example.com")
	_, err := Load("")
	if err == nil {
		t.Fatal("expected validation error")
	}
	if !strings.Contains(err.Error(), "https://") {
		t.Fatalf("unexpected: %v", err)
	}
}

func TestSecretStringDoesNotLeak(t *testing.T) {
	setMinimalValidEnv(t)
	secretVal := strings.Repeat("z", 40)
	t.Setenv("PANDORA_AUTH_PUBLIC_JWT_SECRET", secretVal)
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Auth.PublicJWTSecret.String() != "***" {
		t.Fatalf("String(): %q", cfg.Auth.PublicJWTSecret.String())
	}
	formatted := fmt.Sprintf("%v", cfg.Auth.PublicJWTSecret)
	if strings.Contains(formatted, secretVal) || formatted != "***" {
		t.Fatalf("Sprintf leaked: %q", formatted)
	}
}

// 没设 env 时按生产处理：生产要求 https 的 public_base_url，缺省的本机地址启动不了。
func TestDefaultEnvIsProduction(t *testing.T) {
	// CI 在 job 级设了 PANDORA_ENV=development；空值在 viper 里等同没设
	t.Setenv("PANDORA_ENV", "")
	t.Setenv("PANDORA_DATABASE_URL", "postgres://u:p@127.0.0.1:5432/db")
	t.Setenv("PANDORA_REDIS_URL", "redis://127.0.0.1:6379/0")
	t.Setenv("PANDORA_SECRETS_MASTER_KEY", testMasterKeyB64)
	t.Setenv("PANDORA_AUTH_PUBLIC_JWT_SECRET", strings.Repeat("a", 32))
	t.Setenv("PANDORA_AUTH_ADMIN_JWT_SECRET", strings.Repeat("b", 32))
	if _, err := Load(""); err == nil || !strings.Contains(err.Error(), "production") {
		t.Fatalf("缺省 env 应按 production 校验: %v", err)
	}
}

// 生产环境两个 HTTP 监听必须在回环上（只信 nginx 覆写的 X-Real-IP）；开发环境不限制。
func TestValidateProductionHTTPAddrLoopback(t *testing.T) {
	setMinimalValidEnv(t)
	t.Setenv("PANDORA_ENV", "production")
	t.Setenv("PANDORA_PUBLIC_BASE_URL", "https://panel.example.test")
	t.Setenv("PANDORA_HTTP_ADMIN_ADDR", "0.0.0.0:9001")
	_, err := Load("")
	if err == nil || !strings.Contains(err.Error(), "http.admin.addr") {
		t.Fatalf("应拒绝非回环的 admin 监听: %v", err)
	}

	t.Setenv("PANDORA_ENV", "development")
	if _, err := Load(""); err != nil {
		t.Fatalf("开发环境不限制: %v", err)
	}
}

func TestSingboxRuleSetPrefixFromEnv(t *testing.T) {
	setMinimalValidEnv(t)
	t.Setenv("PANDORA_SUBSCRIPTION_SINGBOX_GEOSITE_URL_PREFIX", "https://mirror.example.com/geosite/")
	t.Setenv("PANDORA_SUBSCRIPTION_SINGBOX_BLOCK_ADS", "true")
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	sb := cfg.Subscription.Singbox
	if sb.GeositeURLPrefix != "https://mirror.example.com/geosite/" || sb.GeoIPURLPrefix != "" || !sb.BlockAds {
		t.Fatalf("得到 %+v", sb)
	}
}

func TestSingboxRuleSetPrefixRejected(t *testing.T) {
	for _, bad := range []string{
		"http://mirror.example.com/geosite/",
		"https://mirror.example.com/geosite",
		"https://mirror.example.com/geosite/?x=1",
		"https://user@mirror.example.com/geosite/",
		"https:///geosite/",
	} {
		t.Run(bad, func(t *testing.T) {
			setMinimalValidEnv(t)
			t.Setenv("PANDORA_SUBSCRIPTION_SINGBOX_GEOIP_URL_PREFIX", bad)
			_, err := Load("")
			if err == nil || !strings.Contains(err.Error(), "geoip_url_prefix") {
				t.Fatalf("应拒绝 %q，得到 %v", bad, err)
			}
		})
	}
}

func TestGRPCNodeDefaults(t *testing.T) {
	setMinimalValidEnv(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.GRPC.Node.Addr != ":9443" {
		t.Fatalf("addr: got %q", cfg.GRPC.Node.Addr)
	}
	if cfg.GRPC.Node.PublicHost != "" {
		t.Fatalf("public_host: got %q", cfg.GRPC.Node.PublicHost)
	}
	if cfg.GRPC.Node.EffectivePublicPort() != 9443 {
		t.Fatalf("EffectivePublicPort: got %d", cfg.GRPC.Node.EffectivePublicPort())
	}
	if cfg.GRPC.Node.ChannelAddr != ":9444" || cfg.GRPC.Node.EffectiveChannelPort() != 9444 {
		t.Fatalf("channel: addr %q port %d", cfg.GRPC.Node.ChannelAddr, cfg.GRPC.Node.EffectiveChannelPort())
	}
}

// WebSocket / HTTPS 通道：channel_public_port 覆盖对外端口；channel_addr 清空即不开通道（对外端口 0）；
// 与 gRPC 同端口、端口不合法都拒绝。
func TestGRPCNodeChannel(t *testing.T) {
	setMinimalValidEnv(t)
	t.Setenv("PANDORA_GRPC_NODE_CHANNEL_PUBLIC_PORT", "8443")
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.GRPC.Node.EffectiveChannelPort() != 8443 {
		t.Fatalf("EffectiveChannelPort: got %d", cfg.GRPC.Node.EffectiveChannelPort())
	}
	t.Setenv("PANDORA_GRPC_NODE_CHANNEL_PUBLIC_PORT", "0")
	// 配置文件里把 channel_addr 写成空即不开通道（环境变量给空值会被当成没设）
	if got := (GRPCServer{Addr: ":9443"}).EffectiveChannelPort(); got != 0 {
		t.Fatalf("没开通道应为 0: %d", got)
	}
	for _, bad := range []string{":9443", "9444", ":70000"} {
		t.Setenv("PANDORA_GRPC_NODE_CHANNEL_ADDR", bad)
		if _, err := Load(""); err == nil || !strings.Contains(err.Error(), "grpc.node.channel_addr") {
			t.Fatalf("channel_addr=%q 应拒绝: %v", bad, err)
		}
	}
}

func TestGRPCNodePublicPortOverride(t *testing.T) {
	setMinimalValidEnv(t)
	t.Setenv("PANDORA_GRPC_NODE_PUBLIC_HOST", "node.example.test")
	t.Setenv("PANDORA_GRPC_NODE_PUBLIC_PORT", "443")
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.GRPC.Node.PublicHost != "node.example.test" {
		t.Fatalf("public_host: got %q", cfg.GRPC.Node.PublicHost)
	}
	if cfg.GRPC.Node.EffectivePublicPort() != 443 {
		t.Fatalf("EffectivePublicPort: got %d", cfg.GRPC.Node.EffectivePublicPort())
	}
}

func TestGRPCNodePublicHostRequiredInProduction(t *testing.T) {
	setMinimalValidEnv(t)
	t.Setenv("PANDORA_ENV", "production")
	t.Setenv("PANDORA_PUBLIC_BASE_URL", "https://panel.example.test")
	_, err := Load("")
	if err == nil {
		t.Fatal("expected validation error")
	}
	if !strings.Contains(err.Error(), "grpc.node.public_host") {
		t.Fatalf("应含 grpc.node.public_host: %v", err)
	}
	t.Setenv("PANDORA_GRPC_NODE_PUBLIC_HOST", "203.0.113.7")
	// 生产环境的其它校验可能仍报错，只要求不再报这个字段
	_, err = Load("")
	if err != nil && strings.Contains(err.Error(), "grpc.node.public_host") {
		t.Fatalf("设 public_host 后不应再报该字段: %v", err)
	}
}

func TestGRPCNodePublicHostInvalid(t *testing.T) {
	for _, bad := range []string{
		"https://x.example.test",
		"x.example.test:9443",
		"bad host",
	} {
		t.Run(bad, func(t *testing.T) {
			setMinimalValidEnv(t)
			t.Setenv("PANDORA_GRPC_NODE_PUBLIC_HOST", bad)
			_, err := Load("")
			if err == nil || !strings.Contains(err.Error(), "grpc.node.public_host") {
				t.Fatalf("应拒绝 %q: %v", bad, err)
			}
		})
	}
	for _, ok := range []string{"::1", "x.example.test"} {
		t.Run(ok, func(t *testing.T) {
			setMinimalValidEnv(t)
			t.Setenv("PANDORA_GRPC_NODE_PUBLIC_HOST", ok)
			_, err := Load("")
			if err != nil {
				t.Fatalf("应接受 %q: %v", ok, err)
			}
		})
	}
}

func TestGRPCNodeAddrInvalid(t *testing.T) {
	setMinimalValidEnv(t)
	t.Setenv("PANDORA_GRPC_NODE_ADDR", "9443")
	_, err := Load("")
	if err == nil || !strings.Contains(err.Error(), "grpc.node.addr") {
		t.Fatalf("应拒绝无冒号的 addr: %v", err)
	}
}

// 节点端分发目录：缺省是发布包装到的位置，部署脚本经 PANDORA_PDND_DIST_DIR 改；只收绝对路径。
func TestPdndDistDir(t *testing.T) {
	setMinimalValidEnv(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Pdnd.DistDir != "/opt/pandora/pdnd-dist" {
		t.Fatalf("缺省 %q", cfg.Pdnd.DistDir)
	}
	t.Setenv("PANDORA_PDND_DIST_DIR", "/srv/pandora/pdnd-dist")
	if cfg, err = Load(""); err != nil || cfg.Pdnd.DistDir != "/srv/pandora/pdnd-dist" {
		t.Fatalf("环境变量覆盖：%+v %v", cfg, err)
	}
	t.Setenv("PANDORA_PDND_DIST_DIR", "pdnd-dist")
	if _, err := Load(""); err == nil || !strings.Contains(err.Error(), "pdnd.dist_dir") {
		t.Fatalf("应拒绝相对路径: %v", err)
	}
}

// 备份目录：缺省 /var/backups/pandora，PANDORA_BACKUP_DIR 覆盖；非空只收绝对路径（配置文件里写空串表示不探测）。
func TestBackupDir(t *testing.T) {
	setMinimalValidEnv(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Backup.Dir != "/var/backups/pandora" {
		t.Fatalf("缺省 %q", cfg.Backup.Dir)
	}
	t.Setenv("PANDORA_BACKUP_DIR", "/srv/backups")
	if cfg, err = Load(""); err != nil || cfg.Backup.Dir != "/srv/backups" {
		t.Fatalf("环境变量覆盖：%+v %v", cfg, err)
	}
	t.Setenv("PANDORA_BACKUP_DIR", "backups")
	if _, err := Load(""); err == nil || !strings.Contains(err.Error(), "backup.dir") {
		t.Fatalf("应拒绝相对路径: %v", err)
	}
}

// 灰名单配置：缺省什么都没有；名单只能写在配置文件里，CrowdSec 拦截器密钥只能走环境变量且不会被打印出来。
func TestDefenseGreylistConfig(t *testing.T) {
	setMinimalValidEnv(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	g := cfg.Defense.Greylist
	if len(g.Lists) != 0 || g.CrowdSec.URL != "" || g.CrowdSec.APIKey.Reveal() != "" {
		t.Fatalf("缺省应为空：%+v", g)
	}

	path := filepath.Join(t.TempDir(), "app.yaml")
	yaml := "defense:\n  greylist:\n    lists:\n      - {name: scanners, url: \"https://example.org/s.txt\", level: 3}\n" +
		"      - {name: abuse, url: \"https://example.org/a.txt\", level: 2}\n    crowdsec:\n      url: http://127.0.0.1:8080\n"
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PANDORA_DEFENSE_GREYLIST_CROWDSEC_API_KEY", "bouncer-key-xyz")
	if cfg, err = Load(path); err != nil {
		t.Fatalf("Load: %v", err)
	}
	g = cfg.Defense.Greylist
	if len(g.Lists) != 2 || g.Lists[0] != (GreylistList{Name: "scanners", URL: "https://example.org/s.txt", Level: 3}) || g.Lists[1].Level != 2 {
		t.Fatalf("名单 %+v", g.Lists)
	}
	if g.CrowdSec.URL != "http://127.0.0.1:8080" || g.CrowdSec.APIKey.Reveal() != "bouncer-key-xyz" {
		t.Fatalf("CrowdSec %+v", g.CrowdSec)
	}
	if strings.Contains(fmt.Sprintf("%v %+v", g.CrowdSec, g.CrowdSec), "bouncer-key-xyz") {
		t.Fatal("密钥不该出现在格式化输出里")
	}

	// 密钥写进配置文件会被拒
	bad := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(bad, []byte("defense:\n  greylist:\n    crowdsec:\n      api_key: leaked\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(bad); err == nil || !strings.Contains(err.Error(), "defense.greylist.crowdsec.api_key") {
		t.Fatalf("应拒绝写在配置文件里的密钥：%v", err)
	}
}

// GeoIP 离线库路径：缺省为标准路径与空 IPv6，支持环境变量覆盖。
func TestGeoIPDefaults(t *testing.T) {
	setMinimalValidEnv(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GeoIP.IPv4DB != "/opt/pandora/geoip/ip2region_v4.xdb" {
		t.Fatalf("IPv4DB 缺省 %q", cfg.GeoIP.IPv4DB)
	}
	if cfg.GeoIP.IPv6DB != "/opt/pandora/geoip/ip2region_v6.xdb" {
		t.Fatalf("IPv6DB 缺省 %q", cfg.GeoIP.IPv6DB)
	}
	t.Setenv("PANDORA_GEOIP_IPV4_DB", "/data/ip2region.xdb")
	t.Setenv("PANDORA_GEOIP_IPV6_DB", "/data/ip2region_v6.xdb")
	if cfg, err = Load(""); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.GeoIP.IPv4DB != "/data/ip2region.xdb" || cfg.GeoIP.IPv6DB != "/data/ip2region_v6.xdb" {
		t.Fatalf("环境变量覆盖得到 %+v", cfg.GeoIP)
	}
}

func TestDoHBaseURL(t *testing.T) {
	setMinimalValidEnv(t)
	t.Setenv("PANDORA_SUBSCRIPTION_DOH_BASE_URL", "https://doh.example.net:2096")
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Subscription.DoHBaseURL != "https://doh.example.net:2096" {
		t.Fatalf("得到 %q", cfg.Subscription.DoHBaseURL)
	}
}

func TestDoHBaseURLRejected(t *testing.T) {
	for _, bad := range []string{
		"http://doh.example.net",
		"https://doh.example.net/pfx",
		"https://doh.example.net?x=1",
		"https://user@doh.example.net",
		"https://",
	} {
		t.Run(bad, func(t *testing.T) {
			setMinimalValidEnv(t)
			t.Setenv("PANDORA_SUBSCRIPTION_DOH_BASE_URL", bad)
			if _, err := Load(""); err == nil {
				t.Fatal("应拒绝")
			}
		})
	}
}

// 纯真库缺省不启用：路径缺省为空（装配时空路径不打开，见 app/wire.go），配置或环境变量写了路径才用。
func TestQQWryDefault(t *testing.T) {
	setMinimalValidEnv(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GeoIP.QQWryDB != "" {
		t.Fatalf("QQWryDB 缺省应为空（不启用），得 %q", cfg.GeoIP.QQWryDB)
	}
	t.Setenv("PANDORA_GEOIP_QQWRY_DB", "/data/q.dat")
	if cfg, err = Load(""); err != nil || cfg.GeoIP.QQWryDB != "/data/q.dat" {
		t.Fatalf("环境变量覆盖失败 %q %v", cfg.GeoIP.QQWryDB, err)
	}
}

// 外部 MMDB 兜底库路径缺省为标准路径，环境变量可覆盖。
func TestExternalGeoDefaults(t *testing.T) {
	setMinimalValidEnv(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GeoIP.CityDB != "/opt/pandora/geoip/dbip-city-lite.mmdb" || cfg.GeoIP.ASNDB != "/opt/pandora/geoip/dbip-asn-lite.mmdb" {
		t.Fatalf("缺省 %q %q", cfg.GeoIP.CityDB, cfg.GeoIP.ASNDB)
	}
	t.Setenv("PANDORA_GEOIP_CITY_DB", "/data/c.mmdb")
	if cfg, err = Load(""); err != nil || cfg.GeoIP.CityDB != "/data/c.mmdb" {
		t.Fatalf("环境变量覆盖失败 %q %v", cfg.GeoIP.CityDB, err)
	}
}

func TestDoHLimitPerHour(t *testing.T) {
	setMinimalValidEnv(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Subscription.DoHLimitPerHour != 1800 {
		t.Fatalf("缺省应为 1800，得到 %d", cfg.Subscription.DoHLimitPerHour)
	}
	t.Setenv("PANDORA_SUBSCRIPTION_DOH_LIMIT_PER_HOUR", "60000")
	cfg, err = Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Subscription.DoHLimitPerHour != 60000 {
		t.Fatalf("得到 %d", cfg.Subscription.DoHLimitPerHour)
	}
	for _, bad := range []string{"0", "-5", "1000001"} {
		t.Setenv("PANDORA_SUBSCRIPTION_DOH_LIMIT_PER_HOUR", bad)
		if _, err := Load(""); err == nil {
			t.Fatalf("%s 应拒绝", bad)
		}
	}
}
