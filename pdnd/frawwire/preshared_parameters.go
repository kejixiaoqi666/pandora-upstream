package frawwire

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/aegispanel/nodeagent/internal/jsoncheck"
	"github.com/pion/webrtc/v4"
)

// PresharedParameters是单次、短期、逐用户的完整预共享协商描述，不是长期公共ICE口令。
// 由可信分发通道提前交换，MAC绑定作用域/用户/会话/角色/时效及完整网络参数。
type PresharedParameters struct {
	Version    int                     `json:"version"`
	Scope      string                  `json:"scope"`
	User       string                  `json:"user"`
	Session    string                  `json:"session"`
	Role       string                  `json:"role"`
	IssuedAt   int64                   `json:"issued_at"`
	ExpiresAt  int64                   `json:"expires_at"`
	ICE        webrtc.ICEParameters    `json:"ice"`
	Candidates []webrtc.ICECandidate   `json:"candidates"`
	DTLS       webrtc.DTLSParameters   `json:"dtls"`
	SCTP       webrtc.SCTPCapabilities `json:"sctp"`
	Proof      string                  `json:"proof"`
}

func validPresharedID(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(value) == 32 && strings.ToLower(value) == value && !bytes.Equal(decoded, make([]byte, 16))
}

func validICEText(value string, minimum, maximum int) bool {
	if len(value) < minimum || len(value) > maximum {
		return false
	}
	for _, c := range value {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '+' || c == '/') {
			return false
		}
	}
	return true
}

func (p PresharedParameters) validate(now time.Time, allow func(net.IP) bool) error {
	if p.Version != 1 || !validPresharedID(p.Scope) || !validPresharedID(p.Session) || p.User == "" || len(p.User) > 256 || allow == nil {
		return errSignal
	}
	if p.IssuedAt <= 0 || p.IssuedAt > now.Unix()+5 || p.ExpiresAt <= p.IssuedAt || p.ExpiresAt-p.IssuedAt > 300 || now.Unix() >= p.ExpiresAt {
		return errSignal
	}
	if !validICEText(p.ICE.UsernameFragment, 4, 256) || !validICEText(p.ICE.Password, 22, 256) || p.ICE.ICELite || p.SCTP.MaxMessageSize != 16384 {
		return errSignal
	}
	if (p.Role != "controlling" && p.Role != "controlled") || (p.Role == "controlling" && p.DTLS.Role != webrtc.DTLSRoleClient) || (p.Role == "controlled" && p.DTLS.Role != webrtc.DTLSRoleServer) {
		return errSignal
	}
	if len(p.DTLS.Fingerprints) != 1 || p.DTLS.Fingerprints[0].Algorithm != "sha-256" {
		return errSignal
	}
	fingerprint := p.DTLS.Fingerprints[0].Value
	decoded, err := hex.DecodeString(strings.ReplaceAll(fingerprint, ":", ""))
	if err != nil || len(decoded) != 32 || len(fingerprint) != 95 || bytes.Equal(decoded, make([]byte, 32)) {
		return errSignal
	}
	for i := 2; i < len(fingerprint); i += 3 {
		if fingerprint[i] != ':' {
			return errSignal
		}
	}
	if len(p.Candidates) == 0 || len(p.Candidates) > 16 {
		return errSignal
	}
	seen := make(map[netip.AddrPort]bool, len(p.Candidates))
	for _, c := range p.Candidates {
		ip, err := netip.ParseAddr(c.Address)
		if err != nil || ip.Zone() != "" {
			return errSignal
		}
		ip = ip.Unmap()
		if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || !allow(net.IP(ip.AsSlice())) || c.Port == 0 || c.Protocol != webrtc.ICEProtocolUDP || c.Component != 1 || c.Typ != webrtc.ICECandidateTypeHost || c.RelatedAddress != "" || c.RelatedPort != 0 || c.TCPType != "" || c.SDPMid != "" || c.SDPMLineIndex != 0 || !validICEText(c.Foundation, 1, 32) || c.Priority == 0 {
			return errSignal
		}
		endpoint := netip.AddrPortFrom(ip, c.Port)
		if seen[endpoint] {
			return errSignal
		}
		seen[endpoint] = true
	}
	return nil
}

func presharedProof(params PresharedParameters, password string) ([]byte, error) {
	if password == "" {
		return nil, errSignal
	}
	params.Proof = ""
	wire, err := json.Marshal(params)
	if err != nil || len(wire) > 16<<10 {
		return nil, errSignal
	}
	key := sha256.Sum256([]byte(password))
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte("pandora/fraw/preshared/v1\x00"))
	_, _ = mac.Write(wire)
	return mac.Sum(nil), nil
}

func signPreshared(params PresharedParameters, password string) (PresharedParameters, error) {
	proof, err := presharedProof(params, password)
	if err != nil {
		return PresharedParameters{}, err
	}
	params.Proof = base64.RawURLEncoding.EncodeToString(proof)
	return params, nil
}

// DecodePreshared验证分发描述，不拨号；所有候选都必须通过宿主当前的远端地址策略。
func DecodePreshared(wire []byte, password string, now time.Time, allow func(net.IP) bool) (PresharedParameters, error) {
	var params PresharedParameters
	if len(wire) > 16<<10 || jsoncheck.Object(wire) != nil {
		return params, errSignal
	}
	// 显式null不能在解码后变成false/0，再复用原有描述的MAC。
	tokens := json.NewDecoder(bytes.NewReader(wire))
	for {
		token, err := tokens.Token()
		if err == io.EOF {
			break
		}
		if err != nil || token == nil {
			return PresharedParameters{}, errSignal
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(wire))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&params) != nil || params.validate(now, allow) != nil {
		return PresharedParameters{}, errSignal
	}
	proof, err := base64.RawURLEncoding.DecodeString(params.Proof)
	expected, proofErr := presharedProof(params, password)
	if err != nil || proofErr != nil || len(proof) != sha256.Size || !hmac.Equal(proof, expected) {
		return PresharedParameters{}, errSignal
	}
	return params, nil
}
