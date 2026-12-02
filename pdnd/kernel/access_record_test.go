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

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/access"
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
	p.recordAccess(nil, route.Meta{UserID: 7, Domain: "Example.COM", Port: 443, Network: "tcp", SourceIP: src}, M.ParseSocksaddr("example.com:443"), false)
	p.recordAccess(nil, route.Meta{UserID: 7, Domain: "Example.COM", Port: 443, Network: "tcp", SourceIP: src}, M.ParseSocksaddr("example.com:443"), true)
	p.recordAccess(nil, route.Meta{UserID: 0, Domain: "ignored.test", Port: 443, Network: "tcp"}, M.ParseSocksaddr("ignored.test:443"), false)
	(&routedDataPlane{}).recordAccess(nil, route.Meta{UserID: 7}, M.Socksaddr{}, false) // 关闭状态：什么都不做
	cancel()
	<-done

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
	text := string(raw)
	for _, want := range []string{`"uid":7`, `"dst":"example.com"`, `"in":"in-1"`, `"conns":2`, `"fail":1`, `"src":"203.0.113.9"`} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s in %s", want, text)
		}
	}
	if strings.Contains(text, "ignored.test") {
		t.Errorf("unknown user recorded: %s", text)
	}
}
