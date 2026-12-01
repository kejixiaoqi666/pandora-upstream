package kernel

import (
	"compress/gzip"
	"context"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/access"
	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
)

func TestRoutedDataPlaneRecordsAccess(t *testing.T) {
	dir := t.TempDir()
	rec, err := access.New(access.Config{Enabled: true}, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { rec.Run(ctx); close(done) }()

	p := &routedDataPlane{tag: "abcd1234/in-1", rec: rec}
	src := netip.MustParseAddr("203.0.113.9")
	p.recordAccess(route.Meta{UserID: 7, Domain: "Example.COM", Port: 443, Network: "tcp", SourceIP: src}, "", M.ParseSocksaddr("example.com:443"), false)
	p.recordAccess(route.Meta{UserID: 7, Domain: "Example.COM", Port: 443, Network: "tcp", SourceIP: src}, "", M.ParseSocksaddr("example.com:443"), true)
	p.recordAccess(route.Meta{UserID: 0, Domain: "ignored.test", Port: 443, Network: "tcp"}, "", M.ParseSocksaddr("ignored.test:443"), false)
	(&routedDataPlane{}).recordAccess(route.Meta{UserID: 7}, "", M.Socksaddr{}, false) // 关闭状态：什么都不做
	cancel()
	<-done

	text := readAccessFile(t, dir)
	for _, want := range []string{`"uid":7`, `"dst":"example.com"`, `"in":"in-1"`, `"conns":2`, `"fail":1`, `"src":"203.0.113.9"`} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s in %s", want, text)
		}
	}
	if strings.Contains(text, "ignored.test") {
		t.Errorf("unknown user recorded: %s", text)
	}
}

// readAccessFile 读留证目录里唯一的一个文件（解压后的文本）。
func readAccessFile(t *testing.T, dir string) string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "abcd1234", "*.ndjson.gz"))
	if len(files) != 1 {
		t.Fatalf("files = %v", files)
	}
	f, _ := os.Open(files[0])
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(zr)
	return string(raw)
}

// 嗅探补了域名的连接：留证同时记真实连的地址与嗅出的域名（嗅出的可以伪造，不能只记它；#117 审查阻塞 1）。
func TestSniffedAccessRecordsRealTargetAndDomain(t *testing.T) {
	allowLoopbackTargets(t)
	withSniffTimeout(t, 5*time.Second)
	dir := t.TempDir()
	rec, err := access.New(access.Config{Enabled: true}, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { rec.Run(ctx); close(done) }()

	srv := newSniffUpstreamServer(t)
	dest := M.SocksaddrFromNet(srv.ln.Addr())
	p := sniffTestPlane(t, core.Route{Matcher: map[string]any{"domain_suffix": "bad.example"}, OutboundTag: BlockTag})
	p.tag, p.rec = "abcd1234/in-1", rec
	meta := route.Meta{IP: dest.Addr, Port: dest.Port, Network: "tcp", Protocol: "vless", UserID: 7, SourceIP: netip.MustParseAddr("203.0.113.9")}
	conn, err := p.DialTCP(context.Background(), meta, dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(sniffClientHello(t, "innocent.example.org")); err != nil {
		t.Fatal(err)
	}
	srv.accept(t)
	_ = conn.Close()
	cancel()
	<-done

	text := readAccessFile(t, dir)
	if want := `"dst":"127.0.0.1 sniffed:innocent.example.org"`; !strings.Contains(text, want) {
		t.Fatalf("留证里没有 %s：%s", want, text)
	}
}
