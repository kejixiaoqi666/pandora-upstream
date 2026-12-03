package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"log/slog"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/node"
	"github.com/aegispanel/nodeagent/panel"
)

func writePanelTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// loadConfigDir 把 body 写成 <dir>/config.json 再加载，dir 里可以先放好 panels.d/。
func loadConfigDir(t *testing.T, dir, body string) (*config, error) {
	t.Helper()
	path := filepath.Join(dir, "config.json")
	writePanelTestFile(t, path, body)
	return loadConfig(path)
}

// 只接一个面板（绝大多数部署）：规格就是主面板一条，状态目录是 cache_dir 本身，与加入多面板支持之前一致。
func TestPanelSpecsSinglePanelUnchanged(t *testing.T) {
	cfg := loadTestConfig(t, `{"cache_dir":"/srv/pandora","panel":{"address":"panel.example.test:9443","identity_dir":"/srv/pandora/id"}}`)
	specs := cfg.panelSpecs()
	if len(specs) != 1 {
		t.Fatalf("规格数 = %d，期望 1", len(specs))
	}
	got := specs[0]
	if !got.Primary || got.Name != primaryPanelName || got.Address != "panel.example.test:9443" ||
		got.IdentityDir != "/srv/pandora/id" || got.StateDir != "/srv/pandora" {
		t.Fatalf("主面板规格 = %+v", got)
	}
	if got.acmeDir() != filepath.Join("/srv/pandora", "acme") {
		t.Fatalf("证书目录 = %q，应与此前的 <cache_dir>/acme 一致", got.acmeDir())
	}
}

func TestLoadConfigPanelsInlineThenDropinsSorted(t *testing.T) {
	dir := t.TempDir()
	writePanelTestFile(t, filepath.Join(dir, "panels.d", "zeta.json"), `{"address":"zeta.example.test:9443"}`)
	writePanelTestFile(t, filepath.Join(dir, "panels.d", "alpha.json"), `{"name":"alpha","address":"alpha.example.test","identity_dir":"/srv/id-alpha"}`)
	writePanelTestFile(t, filepath.Join(dir, "panels.d", "note.txt"), `not a panel`)
	cfg, err := loadConfigDir(t, dir, `{
		"cache_dir":"/var/lib/pn",
		"panel":{"address":"main.example.test:9443"},
		"panels":[{"name":"inline","address":"inline.example.test:9443"}]
	}`)
	if err != nil {
		t.Fatal(err)
	}
	specs := cfg.panelSpecs()
	var names []string
	for _, s := range specs {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "main,inline,alpha,zeta" {
		t.Fatalf("面板顺序 = %v，期望 主面板、数组、抽屉按文件名排序", names)
	}
	if specs[1].StateDir != "/var/lib/pn/panels/inline" || specs[1].IdentityDir != "/var/lib/pn/panels/inline/identity" {
		t.Fatalf("额外面板的缺省目录 = %+v", specs[1])
	}
	if specs[2].IdentityDir != "/srv/id-alpha" || specs[2].StateDir != "/var/lib/pn/panels/alpha" {
		t.Fatalf("抽屉里显式写的 identity_dir 没生效：%+v", specs[2])
	}
	if specs[3].Address != "zeta.example.test:9443" {
		t.Fatalf("文件名当面板名没生效：%+v", specs[3])
	}
}

func TestLoadConfigRejectsBadPanels(t *testing.T) {
	cases := []struct {
		name    string
		config  string
		dropins map[string]string
		want    string
	}{
		{name: "名字不合规", config: `{"panel":{"address":"a.test"},"panels":[{"name":"Bad_Name","address":"b.test"}]}`, want: "不合规"},
		{name: "名字用了主面板的", config: `{"panel":{"address":"a.test"},"panels":[{"name":"main","address":"b.test"}]}`, want: "留给主面板"},
		{name: "名字重复", config: `{"panel":{"address":"a.test"},"panels":[{"name":"x","address":"b.test"},{"name":"x","address":"c.test"}]}`, want: "不止一次"},
		{name: "地址不合法", config: `{"panel":{"address":"a.test"},"panels":[{"name":"x","address":"not a host"}]}`, want: "address"},
		{name: "身份目录与主面板相同", config: `{"panel":{"address":"a.test","identity_dir":"/srv/id"},"panels":[{"name":"x","address":"b.test","identity_dir":"/srv/id/"}]}`, want: "身份目录相同"},
		{name: "拼错的字段", config: `{"panel":{"address":"a.test"},"panels":[{"name":"x","address":"b.test","adress":"oops"}]}`, want: "unknown field"},
		{name: "抽屉里文件名与 name 不一致", config: `{"panel":{"address":"a.test"}}`, dropins: map[string]string{"one.json": `{"name":"two","address":"b.test"}`}, want: "不一致"},
		{name: "抽屉里拼错的字段", config: `{"panel":{"address":"a.test"}}`, dropins: map[string]string{"one.json": `{"address":"b.test","identity":"/x"}`}, want: "unknown field"},
		{name: "抽屉与数组重名", config: `{"panel":{"address":"a.test"},"panels":[{"name":"one","address":"c.test"}]}`, dropins: map[string]string{"one.json": `{"address":"b.test"}`}, want: "不止一次"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range tc.dropins {
				writePanelTestFile(t, filepath.Join(dir, "panels.d", name), body)
			}
			_, err := loadConfigDir(t, dir, tc.config)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v，期望含 %q", err, tc.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 身份加载
// ---------------------------------------------------------------------------

// writeTestIdentity 在 dir 里写一套能通过 panel.LoadIdentity 的身份（自签 CA + 带 URI SAN 的客户端证书）。
func writeTestIdentity(t *testing.T, dir, serverID string) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	uri, _ := url.Parse("spiffe://pandora/server/" + serverID)
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: serverID},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(12 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs: []*url.URL{uri},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	writePanelTestFile(t, filepath.Join(dir, "ca.pem"), string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})))
	writePanelTestFile(t, filepath.Join(dir, "cert.pem"), string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})))
	writePanelTestFile(t, filepath.Join(dir, "key.pem"), string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})))
	writePanelTestFile(t, filepath.Join(dir, "server_id"), serverID+"\n")
}

const (
	idMain  = "0190a000-0000-7000-8000-00000000000a"
	idOther = "0190a000-0000-7000-8000-00000000000b"
)

func twoPanelSpecs(t *testing.T) (specs []panelSpec, mainDir, otherDir string) {
	t.Helper()
	root := t.TempDir()
	mainDir, otherDir = filepath.Join(root, "id-main"), filepath.Join(root, "id-other")
	specs = []panelSpec{
		{Name: primaryPanelName, Primary: true, Address: "a.test:9443", IdentityDir: mainDir, StateDir: root},
		{Name: "other", Address: "b.test:9443", IdentityDir: otherDir, StateDir: panelStateDir(root, "other")},
	}
	return specs, mainDir, otherDir
}

// 只有一个面板时，读不到身份就是启动失败，提示与此前一致。
func TestLoadTenantIdentitiesSinglePanelFailsHard(t *testing.T) {
	specs, _, _ := twoPanelSpecs(t)
	_, err := loadTenantIdentities(specs[:1], slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "还没接入面板") {
		t.Fatalf("err = %v", err)
	}
}

// 有多个面板时，某个面板的身份缺了只跳过它，别的面板照常。
func TestLoadTenantIdentitiesSkipsBrokenPanel(t *testing.T) {
	specs, mainDir, _ := twoPanelSpecs(t)
	writeTestIdentity(t, mainDir, idMain)
	tenants, err := loadTenantIdentities(specs, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if len(tenants) != 1 || tenants[0].spec.Name != primaryPanelName {
		t.Fatalf("应只剩主面板，实际 %d 个", len(tenants))
	}
}

func TestLoadTenantIdentitiesAllBrokenFails(t *testing.T) {
	specs, _, _ := twoPanelSpecs(t)
	if _, err := loadTenantIdentities(specs, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("全部面板的身份都读不到，却启动了")
	}
}

func TestLoadTenantIdentitiesLoadsBothAndRejectsSameServerID(t *testing.T) {
	specs, mainDir, otherDir := twoPanelSpecs(t)
	writeTestIdentity(t, mainDir, idMain)
	writeTestIdentity(t, otherDir, idOther)
	tenants, err := loadTenantIdentities(specs, slog.New(slog.DiscardHandler))
	if err != nil || len(tenants) != 2 {
		t.Fatalf("tenants=%d err=%v", len(tenants), err)
	}

	// 同一个身份配给两个面板：同一台服务器会被报两遍，直接拒绝。
	writeTestIdentity(t, otherDir, idMain)
	if _, err := loadTenantIdentities(specs, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "同一个身份") {
		t.Fatalf("err = %v，期望拒绝重复身份", err)
	}
}

// ---------------------------------------------------------------------------
// 证书来源
// ---------------------------------------------------------------------------

type fixedCerts map[string]*tls.Certificate

func (f fixedCerts) Certificate(id string) (*tls.Certificate, bool) {
	c, ok := f[id]
	return c, ok
}

func certExpiring(at time.Time) *tls.Certificate {
	return &tls.Certificate{Leaf: &x509.Certificate{NotAfter: at}}
}

// 同一个域名被两个面板各申请了一张：内核取到期最晚的。
func TestCertSourcesPrefersLatestExpiry(t *testing.T) {
	soon, late := certExpiring(time.Unix(1_000, 0)), certExpiring(time.Unix(9_000, 0))
	sources := certSources{
		fixedCerts{"only-a.test": soon, "both.test": soon},
		fixedCerts{"both.test": late},
	}
	if got, ok := sources.Certificate("both.test"); !ok || got != late {
		t.Fatal("同名证书应取到期更晚的那张")
	}
	if got, ok := sources.Certificate("only-a.test"); !ok || got != soon {
		t.Fatal("只有一个面板有的证书取不到")
	}
	if _, ok := sources.Certificate("nobody.test"); ok {
		t.Fatal("没人申请的证书不该有")
	}
}

func TestCertSourceForTenants(t *testing.T) {
	if certSourceFor(nil) != nil || certSourceFor([]*tenant{{}, {}}) != nil {
		t.Fatal("没有证书管理时应返回 nil（内核据此报 cert_pending）")
	}
}

// ---------------------------------------------------------------------------
// 关停：最后一轮流量按面板拆分
// ---------------------------------------------------------------------------

// scopedDrainCore 在关停时交出两个面板的流量：两个面板都有名为 n1 的节点、都有用户号 9，
// 这是最容易串账的情形。
type scopedDrainCore struct {
	drainingCore
	out map[string][]core.UserTraffic
}

func (c *scopedDrainCore) CloseAndDrainTraffic() (map[string][]core.UserTraffic, error) {
	c.record("close-and-drain")
	return c.out, nil
}

type reportingLink struct {
	events chan panel.Event
	mu     sync.Mutex
	got    []*nodev1.TrafficReport
}

func (l *reportingLink) Events() <-chan panel.Event                   { return l.events }
func (l *reportingLink) SendHeartbeat(*nodev1.Heartbeat) bool         { return true }
func (l *reportingLink) SendOnline(*nodev1.OnlineIPs) bool            { return true }
func (l *reportingLink) SendConfigAck(*nodev1.ConfigAck) bool         { return true }
func (l *reportingLink) SendUsersAck(*nodev1.UsersAck) bool           { return true }
func (l *reportingLink) SendUpgradeReport(*nodev1.UpgradeReport) bool { return true }
func (l *reportingLink) SendTraffic(r *nodev1.TrafficReport) bool {
	l.mu.Lock()
	l.got = append(l.got, r)
	l.mu.Unlock()
	l.events <- panel.Event{Kind: panel.EventTrafficAck, ReportID: r.GetReportId()}
	return true
}

func (l *reportingLink) entries() []*nodev1.TrafficEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []*nodev1.TrafficEntry
	for _, r := range l.got {
		out = append(out, r.GetEntries()...)
	}
	return out
}

func attachedServer(t *testing.T, serverID string, kernel core.Core) (*node.Server, *reportingLink) {
	t.Helper()
	srv := node.New(node.Options{ServerID: serverID, Kernel: kernel, Logger: slog.New(slog.DiscardHandler)})
	link := &reportingLink{events: make(chan panel.Event, 8)}
	// 主循环已停：用取消了的 ctx 跑一下 Run，只为把会话挂上去。
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	srv.Run(ctx, link)
	link.events <- panel.Event{Kind: panel.EventWelcome, Welcome: &nodev1.Welcome{}}
	return srv, link
}

func TestShutdownTenantsReportsEachPanelsOwnTraffic(t *testing.T) {
	viewA := core.NewScopedCore(nil, core.TagScopePrefix(idMain))
	viewB := core.NewScopedCore(nil, core.TagScopePrefix(idOther))
	kernel := &scopedDrainCore{out: map[string][]core.UserTraffic{
		viewA.Prefix() + "n1": {{ID: 9, Upload: 300, Download: 700}},
		viewB.Prefix() + "n1": {{ID: 9, Upload: 5, Download: 6}},
	}}
	srvA, linkA := attachedServer(t, idMain, viewA)
	srvB, linkB := attachedServer(t, idOther, viewB)
	done := make(chan struct{})
	close(done)

	shutdownTenants(slog.New(slog.DiscardHandler), kernel, []shutdownTarget{
		{name: "a", srv: srvA, loopDone: done, view: viewA},
		{name: "b", srv: srvB, loopDone: done, view: viewB},
	})

	check := func(name string, link *reportingLink, up, down uint64) {
		t.Helper()
		entries := link.entries()
		if len(entries) != 1 {
			t.Fatalf("%s 收到 %d 条流量，期望 1 条（别的面板的流量串过来了，或自己的丢了）：%v", name, len(entries), entries)
		}
		e := entries[0]
		if e.GetNodeId() != "n1" || e.GetUid() != 9 || e.GetUpload() != up || e.GetDownload() != down {
			t.Fatalf("%s 的流量 = %v，期望 n1/9/%d/%d", name, e, up, down)
		}
	}
	check("面板 a", linkA, 300, 700)
	check("面板 b", linkB, 5, 6)
}

// 一个面板的主循环卡住不能拖住另一个面板的收尾，也不能让它的最后一次上报与卡住的主循环并发动状态。
func TestShutdownTenantsSkipsStuckPanelButReportsTheOther(t *testing.T) {
	if testing.Short() {
		t.Skip("要等 5 秒的主循环时限")
	}
	viewA := core.NewScopedCore(nil, core.TagScopePrefix(idMain))
	viewB := core.NewScopedCore(nil, core.TagScopePrefix(idOther))
	kernel := &scopedDrainCore{out: map[string][]core.UserTraffic{
		viewA.Prefix() + "n1": {{ID: 1, Upload: 10, Download: 20}},
		viewB.Prefix() + "n1": {{ID: 2, Upload: 30, Download: 40}},
	}}
	srvA, linkA := attachedServer(t, idMain, viewA)
	srvB, linkB := attachedServer(t, idOther, viewB)
	stopped := make(chan struct{})
	close(stopped)
	stuck := make(chan struct{}) // 永不关闭

	shutdownTenants(slog.New(slog.DiscardHandler), kernel, []shutdownTarget{
		{name: "a", srv: srvA, loopDone: stopped, view: viewA},
		{name: "b", srv: srvB, loopDone: stuck, view: viewB},
	})

	if len(linkA.entries()) != 1 {
		t.Fatalf("正常收尾的面板没把流量报上去：%v", linkA.entries())
	}
	if len(linkB.entries()) != 0 {
		t.Fatalf("主循环没停的面板不该有最后一次上报：%v", linkB.entries())
	}
}
