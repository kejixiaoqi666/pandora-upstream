package outbound

import (
	"context"
	"errors"
	"net/netip"
	"syscall"
	"testing"

	M "github.com/sagernet/sing/common/metadata"
)

func TestDirectBlocksIPv6TransitionAndNAT64PrivateDestinationsDeepHunt(t *testing.T) {
	if !BlockPrivateDestinations() {
		t.Fatal("default must block private destinations")
	}
	bypassCandidates := []struct {
		name string
		ip   string
	}{
		{"NAT64 loopback", "64:ff9b::127.0.0.1"},
		{"NAT64 metadata", "64:ff9b::169.254.169.254"},
		{"NAT64 RFC1918", "64:ff9b::10.0.0.1"},
		{"local NAT64 RFC 8215", "64:ff9b:1::1"},
		{"6to4 loopback", "2002:7f00:0001::1"},
		{"6to4 metadata", "2002:a9fe:a9fe::1"},
		{"Teredo", "2001::1"},
		{"IPv4-compatible loopback", "::7f00:1"},
		{"IPv4-compatible metadata", "::a9fe:a9fe"},
		{"deprecated site-local", "fec0::1"},
		{"zoned NAT64 metadata", "64:ff9b::169.254.169.254%eth0"},
		{"zoned 6to4 loopback", "2002:7f00:0001::1%eth0"},
	}

	ctx := context.Background()
	for _, tc := range bypassCandidates {
		addr := netip.MustParseAddr(tc.ip)
		if !isPrivateDestination(addr) {
			t.Errorf("%s (%s): isPrivateDestination = false, want true", tc.name, tc.ip)
		}

		// Direct TCP literal IP (abort at Control hook so no packet leaves localhost even if unblocked)
		d := NewDirect("direct", "", fixedResolver{addr})
		errReachedDialer := errors.New("reached_os_dialer_without_private_guard_block")
		d.dialer.Control = func(_, _ string, _ syscall.RawConn) error { return errReachedDialer }
		if conn, err := d.DialTCP(ctx, M.SocksaddrFrom(addr, 80)); !errors.Is(err, ErrPrivateDestination) {
			if conn != nil {
				_ = conn.Close()
			}
			t.Errorf("%s (%s): DialTCP literal err = %v, want ErrPrivateDestination", tc.name, tc.ip, err)
		}

		// Direct TCP via DNS resolving to transition/private IPv6
		if conn, err := d.DialTCP(ctx, M.ParseSocksaddrHostPort("evil-rebind.example.test", 80)); !errors.Is(err, ErrPrivateDestination) {
			if conn != nil {
				_ = conn.Close()
			}
			t.Errorf("%s (%s): DialTCP resolved err = %v, want ErrPrivateDestination", tc.name, tc.ip, err)
		}

		// Direct UDP literal IP
		if pc, err := d.ListenUDP(ctx, M.SocksaddrFrom(addr, 53)); !errors.Is(err, ErrPrivateDestination) {
			if pc != nil {
				_ = pc.Close()
			}
			t.Errorf("%s (%s): ListenUDP literal err = %v, want ErrPrivateDestination", tc.name, tc.ip, err)
		}
	}
}
