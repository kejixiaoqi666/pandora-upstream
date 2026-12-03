package sniff

import (
	"testing"

	quic "github.com/apernet/quic-go"
)

func BenchmarkStreamTLS(b *testing.B) {
	hello := tlsClientHello(b, "bench.example.com")
	b.SetBytes(int64(len(hello)))
	b.ReportAllocs()
	for b.Loop() {
		if r, done := Stream(hello); !done || r.Domain == "" {
			b.Fatal(r)
		}
	}
}

func BenchmarkStreamHTTP(b *testing.B) {
	req := []byte("GET /index.html HTTP/1.1\r\nUser-Agent: bench\r\nAccept: */*\r\nHost: bench.example.com\r\n\r\n")
	b.ReportAllocs()
	for b.Loop() {
		if r, done := Stream(req); !done || r.Domain == "" {
			b.Fatal(r)
		}
	}
}

func BenchmarkQUICSniffer(b *testing.B) {
	pkts := captureQUICInitials(b, "bench.example.com", quic.Version1)
	b.ReportAllocs()
	for b.Loop() {
		var s QUICSniffer
		var r Result
		for _, p := range pkts {
			var done bool
			if r, done = s.Add(p); done {
				break
			}
		}
		if r.Domain == "" {
			b.Fatal(r)
		}
	}
}
