package defrules

// 规则包签名方案的实测依据（ADR-003）：5000 条规则的真实包（约 110 KB）上，
// 一次签名 + 一次验签的耗时与吞吐。跑法：
//   go test ./defrules -run '^$' -bench BenchmarkSignVerifyRealSize -benchtime 200x

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"
)

func BenchmarkSignVerifyRealSize(b *testing.B) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		b.Fatal(err)
	}
	rules := make([]Rule, 0, 5000)
	for i := 0; i < 5000; i++ {
		rules = append(rules, Rule{Op: Deny, Level: 4, Prefix: pfx("203.0.113.0/24"), TTL: time.Hour, ID: uint64(i + 1)})
	}
	body, err := Encode(snapshot(1, rules...))
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sig := Sign(priv, body)
		if err := Verify(pub, body, sig); err != nil {
			b.Fatal(err)
		}
	}
}
