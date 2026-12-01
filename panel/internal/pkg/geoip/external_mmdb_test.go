package geoip

import (
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/maxmind/mmdbwriter"
	"github.com/maxmind/mmdbwriter/mmdbtype"
)

// writeIPv4OnlyMMDB 造一份只含 IPv4 树的虚构库（部署方可能换成这类库），只放一个网段。
func writeIPv4OnlyMMDB(t *testing.T, path, dbType, cidr string, rec mmdbtype.Map) {
	t.Helper()
	// 用文档网段做虚构地址，要放开保留网段的限制
	w, err := mmdbwriter.New(mmdbwriter.Options{DatabaseType: dbType, IPVersion: 4, RecordSize: 24, IncludeReservedNetworks: true})
	if err != nil {
		t.Fatal(err)
	}
	_, n, err := net.ParseCIDR(cidr)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Insert(n, rec); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteTo(f); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// 只含 IPv4 的库里，IPv4 映射地址（::ffff:a.b.c.d，ParseAddr 不会自动拆开）要与普通 IPv4 查出同一条
func TestExternalIPv4OnlyDBMatchesMappedAddr(t *testing.T) {
	dir := t.TempDir()
	city, asn := filepath.Join(dir, "city.mmdb"), filepath.Join(dir, "asn.mmdb")
	writeIPv4OnlyMMDB(t, city, "DBIP-City-Lite", "198.51.100.0/24", mmdbtype.Map{
		"country":      mmdbtype.Map{"iso_code": mmdbtype.String("NL"), "names": mmdbtype.Map{"en": mmdbtype.String("Netherlands")}},
		"subdivisions": mmdbtype.Slice{mmdbtype.Map{"names": mmdbtype.Map{"en": mmdbtype.String("North Holland")}}},
		"city":         mmdbtype.Map{"names": mmdbtype.Map{"en": mmdbtype.String("Amsterdam")}},
	})
	writeIPv4OnlyMMDB(t, asn, "DBIP-ASN-Lite", "198.51.100.0/24", mmdbtype.Map{
		"autonomous_system_number":       mmdbtype.Uint32(64500),
		"autonomous_system_organization": mmdbtype.String("Example Hosting"),
	})
	e, err := OpenExternal(city, asn, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	want := ExtLocation{Country: "Netherlands", CountryCode: "NL", Region: "North Holland", City: "Amsterdam", ASN: 64500, Org: "Example Hosting"}
	if got := e.Lookup(netip.MustParseAddr("198.51.100.7")); got != want {
		t.Fatalf("IPv4 查到 %+v，要 %+v", got, want)
	}
	if got := e.Lookup(netip.MustParseAddr("::ffff:198.51.100.7")); got != want {
		t.Fatalf("IPv4 映射地址查到 %+v，要与 IPv4 相同 %+v", got, want)
	}
}
