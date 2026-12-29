package v6core

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDiscoverDNSFiltersIPv6DuplicatesAndCaps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resolv.conf")
	content := "# comment\n" +
		"nameserver 192.0.2.1\n" +
		"nameserver 2001:db8::1\n" +
		"nameserver 192.0.2.1 # duplicate\n" +
		"nameserver 192.0.2.2\n" +
		"nameserver 192.0.2.3\n" +
		"nameserver 192.0.2.4\n" +
		"nameserver 192.0.2.5\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := discoverDNS(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"192.0.2.1:53", "192.0.2.2:53", "192.0.2.3:53", "192.0.2.4:53"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("discoverDNS=%v, want %v", got, want)
	}
}

func TestAppendDNSArgsFallbackWhenResolvMissing(t *testing.T) {
	got := appendDNSArgs([]string{"--proto", "ss2022"}, filepath.Join(t.TempDir(), "missing"))
	want := []string{"--proto", "ss2022", "--dns", "1.1.1.1:53", "--dns", "8.8.8.8:53"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("appendDNSArgs=%v, want %v", got, want)
	}
}

func TestAppendDNSArgsPreservesExplicitDNS(t *testing.T) {
	for _, args := range [][]string{
		{"--proto", "ss2022", "--dns", "127.0.0.53:53"},
		{"--proto", "ss2022", "--dns=192.0.2.53:53"},
	} {
		got := appendDNSArgs(args, filepath.Join(t.TempDir(), "missing"))
		if !reflect.DeepEqual(got, args) {
			t.Fatalf("explicit DNS changed: got %v, want %v", got, args)
		}
	}
}
