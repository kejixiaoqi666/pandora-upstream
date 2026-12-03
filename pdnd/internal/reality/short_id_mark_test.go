package reality

import (
	"crypto/ecdh"
	"crypto/rand"
	"errors"
	"net"
	"testing"
	"time"
)

func TestShortIdAccepted(t *testing.T) {
	base := [8]byte{0xab, 0x12, 0xcd, 0x34}
	long := [8]byte{1, 2, 3, 4, 5, 6, 7, 8}
	cfg := &Config{ShortIds: map[[8]byte]bool{base: true, long: true}}
	marked := [8]byte{0xab, 0x12, 0xcd, 0x34, 0, 0xc0, 0xff, 0xee}
	for _, c := range []struct {
		name string
		id   [8]byte
		mark bool
		want bool
	}{
		{"原值", base, false, true},
		{"8 字节原值", long, true, true},
		{"关着不认专属", marked, false, false},
		{"开着认专属", marked, true, true},
		{"前缀不在名单", [8]byte{0xab, 0x12, 0xcd, 0x35, 0, 0xc0, 0xff, 0xee}, true, false},
		{"8 字节原值的前 4 字节不能当前缀", [8]byte{1, 2, 3, 4, 9, 9, 9, 9}, true, false},
	} {
		cfg.ShortIdMark = c.mark
		if got := cfg.ShortIdAccepted(c.id); got != c.want {
			t.Errorf("%s：得到 %v，想要 %v", c.name, got, c.want)
		}
	}
	if (&Config{}).Clone().ShortIdMark || !(&Config{ShortIdMark: true}).Clone().ShortIdMark {
		t.Fatal("Clone 要带上 ShortIdMark")
	}
}

// 真实握手：专属 short_id 只在 ShortIdMark 打开时通过，握手后 ClientShortId 是客户端发的那个，
// ConnectionState().ServerName 是握手 SNI（handoff 不走 processClientHello，要自己补）。
func TestShortIdMarkHandshake(t *testing.T) {
	for _, mark := range []bool{false, true} {
		key, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		srv, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		cfg := &Config{
			DialContext: (&net.Dialer{}).DialContext, Type: "tcp", Dest: mlkemTestTarget(t),
			ServerNames: map[string]bool{"reality.test": true}, PrivateKey: key.Bytes(),
			ShortIds: map[[8]byte]bool{{0xab, 0x12}: true}, ShortIdMark: mark, SessionTicketsDisabled: true,
		}
		type result struct {
			id  [8]byte
			sni string
			err error
		}
		done := make(chan result, 1)
		go func() {
			raw, acceptErr := srv.Accept()
			if acceptErr != nil {
				done <- result{err: acceptErr}
				return
			}
			defer raw.Close()
			_ = raw.SetDeadline(time.Now().Add(3 * time.Second))
			conn, handErr := ServerHandoff(t.Context(), raw, cfg)
			if handErr != nil {
				var rejected *RejectedError
				if errors.As(handErr, &rejected) && rejected.Target != nil {
					_ = rejected.Target.Close()
				}
				done <- result{err: handErr}
				return
			}
			defer conn.Close()
			done <- result{id: conn.ClientShortId, sni: conn.ConnectionState().ServerName}
		}()
		raw, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", srv.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		sid := []byte{0xab, 0x12, 0, 0, 0, 0xc0, 0xff, 0xee}
		client := Client(raw, &Config{ServerName: "reality.test", PublicKey: key.PublicKey().Bytes(),
			ShortId: sid, MinVersion: VersionTLS13, CurvePreferences: []CurveID{X25519}})
		_ = client.SetDeadline(time.Now().Add(3 * time.Second))
		clientErr := client.HandshakeContext(t.Context())
		_ = client.Close()
		_ = raw.Close()
		r := <-done
		_ = srv.Close()
		if !mark {
			if clientErr == nil || r.err == nil {
				t.Fatalf("ShortIdMark 关着却接受了专属 short_id：client=%v server=%v", clientErr, r.err)
			}
			continue
		}
		if clientErr != nil || r.err != nil {
			t.Fatalf("ShortIdMark 开着应接受：client=%v server=%v", clientErr, r.err)
		}
		if r.id != [8]byte(sid) || r.sni != "reality.test" {
			t.Fatalf("ClientShortId=%x sni=%q", r.id, r.sni)
		}
	}
}
