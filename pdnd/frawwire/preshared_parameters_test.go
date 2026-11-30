package frawwire

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func presharedParametersFixture() PresharedParameters {
	now := time.Now().Unix()
	return PresharedParameters{Version: 1, Scope: strings.Repeat("01", 16), User: "public-user-fixture", Session: strings.Repeat("02", 16), Role: "controlling", IssuedAt: now, ExpiresAt: now + 60,
		ICE:        webrtc.ICEParameters{UsernameFragment: "publicIceUser", Password: strings.Repeat("publicIceFixture", 2)},
		Candidates: []webrtc.ICECandidate{{Foundation: "1234", Priority: 2130706431, Address: "192.0.2.1", Protocol: webrtc.ICEProtocolUDP, Port: 23456, Typ: webrtc.ICECandidateTypeHost, Component: 1}},
		DTLS:       webrtc.DTLSParameters{Role: webrtc.DTLSRoleClient, Fingerprints: []webrtc.DTLSFingerprint{{Algorithm: "sha-256", Value: strings.TrimSuffix(strings.Repeat("01:", 32), ":")}}},
		SCTP:       webrtc.SCTPCapabilities{MaxMessageSize: 16384}}
}

// 期望值由Node标准crypto的SHA256/HMAC独立计算，输入全部是公开虚构夹具。
func TestPresharedParametersIndependentGolden(t *testing.T) {
	params := presharedParametersFixture()
	params.IssuedAt, params.ExpiresAt = 1800000000, 1800000060
	signed, err := signPreshared(params, "public-preshared-password")
	if err != nil {
		t.Fatal(err)
	}
	const expectedHex = "00b35ef9c5e6468f9c2f792ec90b89245004c378aaf147bbb0e10a5d04295c88"
	proof, err := base64.RawURLEncoding.DecodeString(signed.Proof)
	if err != nil || hex.EncodeToString(proof) != expectedHex {
		t.Fatalf("独立预共享MAC向量=%x，期望%s，解码错误=%v", proof, expectedHex, err)
	}
	wire, err := json.Marshal(signed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodePreshared(wire, "public-preshared-password", time.Unix(1800000001, 0), func(net.IP) bool { return true }); err != nil {
		t.Fatal(err)
	}
}

func TestPresharedParametersStrictAndBound(t *testing.T) {
	allow := func(ip net.IP) bool { return ip.Equal(net.ParseIP("192.0.2.1")) }
	encode := func(p PresharedParameters) []byte {
		t.Helper()
		signed, err := signPreshared(p, "public-preshared-password")
		if err != nil {
			t.Fatal(err)
		}
		wire, err := json.Marshal(signed)
		if err != nil {
			t.Fatal(err)
		}
		return wire
	}
	wire := encode(presharedParametersFixture())
	if _, err := DecodePreshared(wire, "public-preshared-password", time.Now(), allow); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodePreshared(wire, "wrong-public-password", time.Now(), allow); err == nil {
		t.Fatal("错密码仍接受描述")
	}
	if _, err := DecodePreshared(wire, "public-preshared-password", time.Now(), func(net.IP) bool { return false }); err == nil {
		t.Fatal("候选策略拒绝仍接受")
	}
	for name, mutate := range map[string]func(*PresharedParameters){
		"version":        func(p *PresharedParameters) { p.Version = 2 },
		"scope":          func(p *PresharedParameters) { p.Scope = strings.Repeat("00", 16) },
		"session":        func(p *PresharedParameters) { p.Session = "bad" },
		"expired":        func(p *PresharedParameters) { p.IssuedAt -= 120; p.ExpiresAt -= 120 },
		"long_life":      func(p *PresharedParameters) { p.ExpiresAt = p.IssuedAt + 301 },
		"future":         func(p *PresharedParameters) { p.IssuedAt += 10; p.ExpiresAt += 10 },
		"role":           func(p *PresharedParameters) { p.Role = "controlled" },
		"ice_lite":       func(p *PresharedParameters) { p.ICE.ICELite = true },
		"ice_secret":     func(p *PresharedParameters) { p.ICE.Password = "short" },
		"fingerprint":    func(p *PresharedParameters) { p.DTLS.Fingerprints[0].Value = strings.Repeat("01", 32) },
		"message_limit":  func(p *PresharedParameters) { p.SCTP.MaxMessageSize = 65536 },
		"wildcard":       func(p *PresharedParameters) { p.Candidates[0].Address = "0.0.0.0" },
		"hostname":       func(p *PresharedParameters) { p.Candidates[0].Address = "host.example.test" },
		"candidate_type": func(p *PresharedParameters) { p.Candidates[0].Typ = webrtc.ICECandidateTypeRelay },
		"duplicate":      func(p *PresharedParameters) { p.Candidates = append(p.Candidates, p.Candidates[0]) },
	} {
		t.Run(name, func(t *testing.T) {
			p := presharedParametersFixture()
			mutate(&p)
			if _, err := DecodePreshared(encode(p), "public-preshared-password", time.Now(), allow); err == nil {
				t.Fatal("非法描述即使MAC正确也不能接受")
			}
		})
	}
	// 正确签名后逐项改声明，不能以相同密码下的其它身份、会话或网络参数替换。
	for _, field := range []string{"user", "session", "scope", "expires_at"} {
		t.Run("tamper_"+field, func(t *testing.T) {
			var object map[string]any
			if json.Unmarshal(wire, &object) != nil {
				t.Fatal("测试JSON无效")
			}
			if field == "expires_at" {
				object[field] = time.Now().Unix() + 30
			} else {
				object[field] = strings.Repeat("03", 16)
			}
			changed, _ := json.Marshal(object)
			if _, err := DecodePreshared(changed, "public-preshared-password", time.Now(), allow); err == nil {
				t.Fatal("篡改声明仍通过MAC")
			}
		})
	}
}

func TestPresharedParametersRejectsNullUnknownAndDuplicate(t *testing.T) {
	p, err := signPreshared(presharedParametersFixture(), "public-preshared-password")
	if err != nil {
		t.Fatal(err)
	}
	wire, _ := json.Marshal(p)
	for name, wire := range map[string][]byte{
		"null_ice_lite":     []byte(strings.Replace(string(wire), `"iceLite":false`, `"iceLite":null`, 1)),
		"null_related_port": []byte(strings.Replace(string(wire), `"relatedPort":0`, `"relatedPort":null`, 1)),
		"unknown":           append([]byte(`{"unknown":true,`), wire[1:]...),
		"duplicate":         append([]byte(`{"version":1,`), wire[1:]...),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodePreshared(wire, "public-preshared-password", time.Now(), func(net.IP) bool { return true }); err == nil {
				t.Fatal("非法JSON被当作已签名描述接受")
			}
		})
	}
}
