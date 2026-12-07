package sniff

import (
	"bytes"
	"strings"
	"testing"

	quic "github.com/apernet/quic-go"
)

func TestNormalizeDomainRejectsEmptyLabelsAndDoubleTrailingDotDeepHunt(t *testing.T) {
	badInputs := []string{
		"..",
		"...",
		"example.com..",
		"127.0.0.1..",
		".example.com",
		"a..example.com",
		"example..com.",
	}
	for _, in := range badInputs {
		if got := normalizeDomain([]byte(in)); got != "" {
			t.Errorf("normalizeDomain(%q) = %q, want empty", in, got)
		}
	}

	// Single trailing dot remains valid (RFC FQDN) and idempotent.
	if got := normalizeDomain([]byte("Example.COM.")); got != "example.com" {
		t.Fatalf("normalizeDomain(%q) = %q, want example.com", "Example.COM.", got)
	}

	// HTTP Host with double trailing dot must not violate checkResult idempotency
	// or bypass IP literal rejection.
	for _, host := range []string{"example.com..", "127.0.0.1..", ".."} {
		r, done := Stream([]byte("GET / HTTP/1.1\r\nHost: " + host + "\r\n\r\n"))
		if !done {
			t.Fatalf("Host %q did not settle", host)
		}
		checkResult(t, r)
		if r.Domain != "" {
			t.Errorf("Host %q produced non-empty domain %q", host, r.Domain)
		}
	}
}

func FuzzSniffStreamAndQUICDeepHunt(f *testing.F) {
	hello := tlsClientHello(f, "deephunt.example.com")
	hs := handshakeOf(f, hello)
	half := len(hs) / 2
	quicSeeds := captureQUICInitials(f, "quic.example.com", quic.Version1)

	f.Add(hello, []byte{1, 2, 3, 4}, cryptoFrame(0, hs[:half]), cryptoFrame(half, hs[half:]), uint16(13), uint16(77), false)
	f.Add(records(hs, 3, 19, 64), []byte{9, 8, 7, 6, 5, 4, 3, 2}, cryptoFrame(half, hs[half:]), cryptoFrame(0, hs[:half]), uint16(5), uint16(29), true)
	f.Add([]byte("GET / HTTP/1.1\r\nHost: Example.COM..\r\n\r\n"), []byte{1}, []byte{0x02, 0, 0, 1, 0, 1}, []byte{0x1c}, uint16(10), uint16(25), false)
	f.Add([]byte("CONNECT 127.0.0.1..:443 HTTP/1.1\r\nHost: 127.0.0.1..\r\n\r\n"), []byte{}, []byte{0x06, 0x00, 0x04, 1, 0, 0, 1}, []byte{0x00}, uint16(8), uint16(16), true)
	f.Add([]byte("\x13BitTorrent protocol\x00\x00\x00"), []byte{2, 2}, []byte{0x03, 0, 0, 0, 0, 0, 0, 0}, []byte{}, uint16(4), uint16(12), false)
	f.Add(joinPackets(quicSeeds), []byte{4, 5, 6, 7}, []byte{0x01, 0x00}, []byte{0x06, 0x40, 0x10}, uint16(3), uint16(99), false)

	f.Fuzz(func(t *testing.T, streamData, dcid, qFirst, qSecond []byte, cut1, cut2 uint16, v2 bool) {
		// 1) normalizeDomain idempotency & label invariants on arbitrary bytes
		if dom := normalizeDomain(streamData); dom != "" {
			if strings.HasPrefix(dom, ".") || strings.HasSuffix(dom, ".") || strings.Contains(dom, "..") {
				t.Fatalf("normalizeDomain(%q) returned invalid domain %q", streamData, dom)
			}
			if again := normalizeDomain([]byte(dom)); again != dom {
				t.Fatalf("normalizeDomain not idempotent: %q -> %q", dom, again)
			}
		}

		// 2) StreamSniffer 1-shot vs 3-chunk incremental equivalence
		full, fullDone := Stream(streamData)
		checkResult(t, full)
		if len(streamData) > 0 {
			a := int(cut1) % (len(streamData) + 1)
			b := int(cut2) % (len(streamData) + 1)
			if a > b {
				a, b = b, a
			}
			var s StreamSniffer
			r1, d1 := s.Add(streamData[:a])
			checkResult(t, r1)
			if d1 && (!fullDone || r1 != full) {
				t.Fatalf("prefix(%d) settled %+v != full %+v (done=%v)", a, r1, full, fullDone)
			}
			r2, d2 := s.Add(streamData[a:b])
			checkResult(t, r2)
			if d1 && (r2 != r1 || !d2) {
				t.Fatalf("changed after done at cut1: %+v -> %+v (done=%v)", r1, r2, d2)
			}
			r3, d3 := s.Add(streamData[b:])
			checkResult(t, r3)
			if r3 != full || d3 != fullDone {
				t.Fatalf("3-chunk (%d,%d) got %+v done=%v, want %+v done=%v", a, b, r3, d3, full, fullDone)
			}
		}

		// 3) QUICSniffer on raw split packets
		var qRaw QUICSniffer
		var last Result
		settled := false
		for pkt := range splitPackets(streamData) {
			r, done := qRaw.Add(pkt)
			checkResult(t, r)
			if settled && r != last {
				t.Fatalf("QUIC raw changed after done: %+v -> %+v", last, r)
			}
			last, settled = r, settled || done
		}

		// 4) QUICSniffer on sealed decrypted frames (v1 / v2)
		if len(dcid) > quicMaxCID {
			dcid = dcid[:quicMaxCID]
		}
		version := uint32(quicV1)
		if v2 {
			version = quicV2
		}
		if len(qFirst) > 4096 {
			qFirst = qFirst[:4096]
		}
		if len(qSecond) > 4096 {
			qSecond = qSecond[:4096]
		}
		var qPlain QUICSniffer
		p1 := sealInitial(t, dcid, version, 0, bytes.Clone(qFirst))
		p2 := sealInitial(t, dcid, version, 1, bytes.Clone(qSecond))
		r1, d1 := qPlain.Add(p1)
		checkResult(t, r1)
		r2, d2 := qPlain.Add(p2)
		checkResult(t, r2)
		if d1 && (r2 != r1 || !d2) {
			t.Fatalf("QUIC plaintext changed after done: %+v -> %+v (done=%v)", r1, r2, d2)
		}
	})
}
