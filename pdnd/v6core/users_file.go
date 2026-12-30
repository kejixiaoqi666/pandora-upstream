package v6core

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func rawStringStrict(m map[string]any, key string) (string, bool, error) {
	v, ok := m[key]
	if !ok {
		return "", false, nil
	}
	s, ok := v.(string)
	if !ok {
		return "", true, fmt.Errorf("v6core: %s must be a string", key)
	}
	return s, true, nil
}
func rawBool(m map[string]any, key string) (bool, bool) {
	v, ok := m[key]
	if !ok {
		return false, false
	}
	b, ok := v.(bool)
	return b, ok
}
func rawBoolStrict(m map[string]any, key string) (bool, bool, error) {
	v, ok := m[key]
	if !ok {
		return false, false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, true, fmt.Errorf("v6core: %s must be a boolean", key)
	}
	return b, true, nil
}
func rawIntStrict(m map[string]any, key string) (int, bool, error) {
	v, ok := m[key]
	if !ok {
		return 0, false, nil
	}
	var n int64
	switch x := v.(type) {
	case int:
		return x, true, nil
	case int64:
		n = x
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || math.Trunc(x) != x || x < float64(-int64(^uint(0)>>1)-1) || x > float64(int64(^uint(0)>>1)) {
			return 0, true, fmt.Errorf("v6core: %s must be an integer", key)
		}
		n = int64(x)
	case float32:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
			return 0, true, fmt.Errorf("v6core: %s must be an integer", key)
		}
		n = int64(x)
	case json.Number:
		var err error
		n, err = x.Int64()
		if err != nil {
			return 0, true, fmt.Errorf("v6core: %s must be an integer", key)
		}
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false, nil
		}
		var err error
		n, err = strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, true, fmt.Errorf("v6core: %s must be an integer", key)
		}
	default:
		return 0, true, fmt.Errorf("v6core: %s must be an integer", key)
	}
	if int64(int(n)) != n {
		return 0, true, fmt.Errorf("v6core: %s is out of range", key)
	}
	return int(n), true, nil
}
func rawDurationSecondsStrict(m map[string]any, key string, minSec, maxSec int) (int, bool, error) {
	v, ok := m[key]
	if !ok {
		return 0, false, nil
	}
	if v == nil {
		return 0, true, fmt.Errorf("v6core: invalid %s", key)
	}
	if s, isString := v.(string); isString {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0, false, nil
		}
		if n, err := strconv.Atoi(s); err == nil {
			if n < minSec || n > maxSec {
				return 0, true, fmt.Errorf("v6core: %s out of range", key)
			}
			return n, true, nil
		}
		d, err := time.ParseDuration(s)
		if err != nil || d%time.Second != 0 {
			return 0, true, fmt.Errorf("v6core: invalid %s", key)
		}
		n := int(d / time.Second)
		if n < minSec || n > maxSec {
			return 0, true, fmt.Errorf("v6core: %s out of range", key)
		}
		return n, true, nil
	}
	n, present, err := rawIntStrict(m, key)
	if err != nil {
		return 0, present, err
	}
	if present && (n < minSec || n > maxSec) {
		return 0, true, fmt.Errorf("v6core: %s out of range", key)
	}
	return n, present, nil
}
func rawStringSlice(m map[string]any, key string) ([]string, bool) {
	v, ok := m[key]
	if !ok {
		return nil, true
	}
	if a, ok := v.([]any); ok {
		out := make([]string, len(a))
		for i, x := range a {
			var yes bool
			out[i], yes = x.(string)
			if !yes {
				return nil, false
			}
		}
		return out, true
	}
	if a, ok := v.([]string); ok {
		return append([]string(nil), a...), true
	}
	return nil, false
}
func validateCommonStringMap(raw map[string]any, key string) error {
	v, ok := raw[key]
	if !ok {
		return nil
	}
	switch m := v.(type) {
	case map[string]string:
		if m == nil {
			return fmt.Errorf("v6core: %s must be a string map", key)
		}
		return nil
	case map[string]any:
		if m == nil {
			return fmt.Errorf("v6core: %s must be a string map", key)
		}
		for _, item := range m {
			if _, isString := item.(string); !isString {
				return fmt.Errorf("v6core: %s values must be strings", key)
			}
		}
		return nil
	default:
		return fmt.Errorf("v6core: %s must be a string map", key)
	}
}
func validateOptionalStringSlice(raw map[string]any, key string) error {
	v, ok := raw[key]
	if !ok {
		return nil
	}
	switch s := v.(type) {
	case []string:
		if s == nil {
			return fmt.Errorf("v6core: %s must be a string array", key)
		}
		return nil
	case []any:
		if s == nil {
			return fmt.Errorf("v6core: %s must be a string array", key)
		}
		for _, item := range s {
			if _, isString := item.(string); !isString {
				return fmt.Errorf("v6core: %s must be a string array", key)
			}
		}
		return nil
	default:
		return fmt.Errorf("v6core: %s must be a string array", key)
	}
}
func hasNonEmpty(m map[string]any, key string) bool {
	v, ok := m[key]
	if !ok || v == nil {
		return false
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) != ""
	case []any:
		return len(x) > 0
	case []string:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}
func flessListenerAddress(value string) (string, error) {
	value = strings.TrimSpace(value)
	if ip := net.ParseIP(value); ip != nil && ip.To4() != nil {
		return ip.To4().String(), nil
	}
	host, port, err := net.SplitHostPort(value)
	if err != nil || net.ParseIP(host) == nil || net.ParseIP(host).To4() == nil || port != "443" {
		return "", fmt.Errorf("v6core: additional listener must be IPv4 or IPv4:443")
	}
	return net.ParseIP(host).To4().String(), nil
}
func flessAdditionalListeners(value any) ([]map[string]any, error) {
	var out []map[string]any
	switch x := value.(type) {
	case []any:
		out = make([]map[string]any, 0, len(x))
		for _, item := range x {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("v6core: additional listener must be an object")
			}
			out = append(out, m)
		}
	case []map[string]any:
		out = append([]map[string]any(nil), x...)
	default:
		return nil, fmt.Errorf("v6core: additional_listeners must be an object array")
	}
	return out, nil
}
func normalizeFlessStrings(v any) ([]string, bool) {
	if v == nil {
		return nil, true
	}
	switch s := v.(type) {
	case []string:
		return s, true
	case []any:
		out := make([]string, len(s))
		for i, item := range s {
			str, ok := item.(string)
			if !ok {
				return nil, false
			}
			out[i] = str
		}
		return out, true
	default:
		return nil, false
	}
}
func equalFlessField(a, b any) bool {
	if sa, okA := normalizeFlessStrings(a); okA {
		if sb, okB := normalizeFlessStrings(b); okB {
			if len(sa) != len(sb) {
				return false
			}
			for i := range sa {
				if sa[i] != sb[i] {
					return false
				}
			}
			return true
		}
	}
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}
func allZero(value []byte) bool {
	for _, b := range value {
		if b != 0 {
			return false
		}
	}
	return true
}
const (
	// probePanelUID 是面板侧保留的特殊用户 ID（如探测账号），写入 V6 users.tab 时映射为确定性正整数 ID。
	probePanelUID int64 = -1
	// probeWireUID 是 probePanelUID 在 V6 users.tab 与子进程事件中的确定性保留 ID。
	// 取 math.MaxInt64 可同时满足正整数线协议 ID、Go int64 非负与 stderr 解析上界。
	probeWireUID uint64 = math.MaxInt64
)

// mapUserIDToWire 将面板用户 ID 映射为写入 V6 users.tab 的正整数 ID。
// 仅放行 uid > 0（且不与 probeWireUID 碰撞）和 uid == -1；严格拒绝 uid == 0 与 uid <= -2。
func mapUserIDToWire(panelUID int64) (uint64, error) {
	switch {
	case panelUID == probePanelUID:
		return probeWireUID, nil
	case panelUID == 0 || panelUID <= -2:
		return 0, fmt.Errorf("user %d has invalid id", panelUID)
	case uint64(panelUID) == probeWireUID:
		return 0, fmt.Errorf("user %d collides with reserved id mapping for uid=%d", panelUID, probePanelUID)
	default:
		return uint64(panelUID), nil
	}
}

// unmapWireUIDToPanel 将 V6 子进程上报的 wire user_id 逆映射回面板用户 ID。
func unmapWireUIDToPanel(wireUID uint64) int64 {
	if wireUID == probeWireUID {
		return probePanelUID
	}
	return int64(wireUID)
}

func PartitionUsers(users []core.User) PartitionedUsers {
	out := PartitionedUsers{Accepted: make([]core.User, 0, len(users)), Rejected: make([]RejectedUser, 0)}
	for _, u := range users {
		reasons := make([]string, 0, 6)
		if u.ChainCode != 0 {
			reasons = append(reasons, "chain_code_unsupported")
		}
		if u.ID == 0 || u.ID <= -2 {
			reasons = append(reasons, "id_non_positive")
		} else if u.ID > 0 && uint64(u.ID) == probeWireUID {
			reasons = append(reasons, "id_reserved_collision")
		}
		if u.DeviceLimit < 0 {
			reasons = append(reasons, "device_limit_negative")
		} else if uint64(u.DeviceLimit) > math.MaxUint32 {
			reasons = append(reasons, "device_limit_too_large")
		}
		if u.SpeedLimit < 0 {
			reasons = append(reasons, "speed_limit_negative")
		} else if uint64(u.SpeedLimit) > math.MaxUint32 {
			reasons = append(reasons, "speed_limit_too_large")
		}
		if u.ConnLimit < 0 {
			reasons = append(reasons, "conn_limit_negative")
		} else if uint64(u.ConnLimit) > math.MaxUint32 {
			reasons = append(reasons, "conn_limit_too_large")
		}
		if strings.TrimSpace(u.UUID) == "" {
			reasons = append(reasons, "empty_uuid")
		}
		if strings.ContainsAny(u.UUID, "\t\r\n\x00") {
			reasons = append(reasons, "invalid_uuid_chars")
		}
		if len(reasons) > 0 {
			out.Rejected = append(out.Rejected, RejectedUser{UID: u.ID, Reason: strings.Join(reasons, ",")})
		} else {
			out.Accepted = append(out.Accepted, u)
		}
	}
	sort.Slice(out.Accepted, func(i, j int) bool { return out.Accepted[i].ID < out.Accepted[j].ID })
	sort.Slice(out.Rejected, func(i, j int) bool { return out.Rejected[i].UID < out.Rejected[j].UID })
	return out
}

func validUser(u core.User) error {
	if _, err := mapUserIDToWire(u.ID); err != nil {
		return err
	}
	if strings.TrimSpace(u.UUID) == "" {
		return fmt.Errorf("user %d has empty uuid", u.ID)
	}
	if strings.ContainsAny(u.UUID, "\t\r\n\x00") {
		return fmt.Errorf("user %d has invalid uuid", u.ID)
	}
	if u.DeviceLimit < 0 || uint64(u.DeviceLimit) > math.MaxUint32 {
		return fmt.Errorf("user %d has invalid device limit", u.ID)
	}
	if u.SpeedLimit < 0 || uint64(u.SpeedLimit) > math.MaxUint32 {
		return fmt.Errorf("user %d has invalid speed limit", u.ID)
	}
	if u.ConnLimit < 0 || uint64(u.ConnLimit) > math.MaxUint32 {
		return fmt.Errorf("user %d has invalid conn limit", u.ID)
	}
	return nil
}

func RenderUsersFile(spec *TranslatedInbound, users []core.User) ([]byte, []string, error) {
	if spec == nil {
		return nil, nil, fmt.Errorf("v6core: nil translated inbound")
	}
	if len(users) > 4096 {
		return nil, nil, fmt.Errorf("v6core: too many users")
	}
	if spec.UsersProto == UsersProtoSSClassicAES128 && len(users) == 0 && spec.ClassicPassword != "" {
		users = []core.User{{ID: 1, UUID: spec.ClassicPassword}}
	}
	type mappedUser struct {
		user   core.User
		wireID uint64
	}
	sorted := append([]core.User(nil), users...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	seen := make(map[string]bool, len(sorted))
	seenID := make(map[int64]struct{}, len(sorted))
	seenWireID := make(map[uint64]struct{}, len(sorted))
	mapped := make([]mappedUser, 0, len(sorted))
	for _, u := range sorted {
		if e := validUser(u); e != nil {
			return nil, nil, e
		}
		wireID, e := mapUserIDToWire(u.ID)
		if e != nil {
			return nil, nil, e
		}
		if _, exists := seenID[u.ID]; exists {
			return nil, nil, fmt.Errorf("v6core: duplicate user id %d", u.ID)
		}
		if _, exists := seenWireID[wireID]; exists {
			return nil, nil, fmt.Errorf("v6core: duplicate mapped user id %d", wireID)
		}
		seenID[u.ID] = struct{}{}
		seenWireID[wireID] = struct{}{}
		key := strings.ToLower(u.UUID)
		if seen[key] {
			return nil, nil, fmt.Errorf("v6core: duplicate user credential")
		}
		seen[key] = true
		mapped = append(mapped, mappedUser{user: u, wireID: wireID})
	}
	sort.Slice(mapped, func(i, j int) bool { return mapped[i].wireID < mapped[j].wireID })
	var b bytes.Buffer
	b.WriteString("# v6-users-file\n")
	secrets := make([]string, 0, len(mapped)+1)
	line := func(parts ...string) { b.WriteString(strings.Join(parts, "\t")); b.WriteByte('\n') }
	switch spec.UsersProto {
	case UsersProtoSS2022AES:
		if spec.SS2022KeyLen != 16 && spec.SS2022KeyLen != 32 {
			return nil, nil, fmt.Errorf("v6core: invalid ss2022 key length")
		}
		if spec.SS2022ServerB64 == "" {
			return nil, nil, fmt.Errorf("v6core: missing ss2022 server key")
		}
		line("server", "psk", spec.SS2022ServerB64)
		secrets = append(secrets, spec.SS2022ServerB64)
		for _, m := range mapped {
			u := m.user
			sum := sha256.Sum256([]byte("pandora/ss2022/user-psk/v1\x00" + strings.ToLower(u.UUID)))
			psk := base64.StdEncoding.EncodeToString(sum[:spec.SS2022KeyLen])
			line("user", strconv.FormatUint(m.wireID, 10), "psk", psk)
			secrets = append(secrets, psk)
		}
	case UsersProtoTUIC:
		for _, m := range mapped {
			u := m.user
			id := strconv.FormatUint(m.wireID, 10)
			line("user", id, "uuid", u.UUID)
			line("user", id, "password", u.UUID)
			secrets = append(secrets, u.UUID)
		}
	case UsersProtoVLESS:
		for _, m := range mapped {
			u := m.user
			id := strconv.FormatUint(m.wireID, 10)
			if spec.VLESSFlow != "" {
				line("user", id, "uuid", u.UUID, spec.VLESSFlow)
			} else {
				line("user", id, "uuid", u.UUID)
			}
			secrets = append(secrets, u.UUID)
		}
	case UsersProtoVMess:
		for _, m := range mapped {
			u := m.user
			if !uuidPattern.MatchString(u.UUID) || len(u.UUID) != 36 {
				return nil, nil, fmt.Errorf("v6core: invalid vmess uuid")
			}
			line("user", strconv.FormatUint(m.wireID, 10), "uuid", u.UUID)
			secrets = append(secrets, u.UUID)
		}
	case UsersProtoAnyTLS, UsersProtoTrojan, UsersProtoHysteria2, UsersProtoHY3, UsersProtoFless, UsersProtoFraw, UsersProtoTsubasa, UsersProtoSSClassicAES128:
		for _, m := range mapped {
			u := m.user
			line("user", strconv.FormatUint(m.wireID, 10), "password", u.UUID)
			secrets = append(secrets, u.UUID)
		}
	case UsersProtoSOCKS, UsersProtoHTTP:
		for _, m := range mapped {
			u := m.user
			if strings.ContainsRune(u.UUID, ':') || len(u.UUID) > 128 {
				return nil, nil, fmt.Errorf("v6core: invalid proxy user credential")
			}
			line("user", strconv.FormatUint(m.wireID, 10), "password", u.UUID+":"+u.UUID)
			secrets = append(secrets, u.UUID, u.UUID+":"+u.UUID, base64.StdEncoding.EncodeToString([]byte(u.UUID+":"+u.UUID)))
		}
	case UsersProtoNaive:
		for _, m := range mapped {
			u := m.user
			if strings.ContainsRune(u.UUID, ':') {
				return nil, nil, fmt.Errorf("v6core: naive user credential must not contain ':'")
			}
			line("user", strconv.FormatUint(m.wireID, 10), "password", u.UUID+":"+u.UUID)
			secrets = append(secrets, u.UUID, u.UUID+":"+u.UUID)
		}
	case UsersProtoMieru:
		for _, m := range mapped {
			u := m.user
			line("user", strconv.FormatUint(m.wireID, 10), "mieru", u.UUID, u.UUID)
			secrets = append(secrets, u.UUID)
		}
	default:
		return nil, nil, fmt.Errorf("v6core: unsupported users protocol")
	}
	for _, m := range mapped {
		u := m.user
		id := strconv.FormatUint(m.wireID, 10)
		if u.DeviceLimit > 0 {
			line("limit", id, "devices", fmt.Sprintf("%d", u.DeviceLimit))
		}
		if u.SpeedLimit > 0 {
			line("limit", id, "speed_kbps", fmt.Sprintf("%d", u.SpeedLimit))
		}
		if u.ConnLimit > 0 {
			line("limit", id, "conns", fmt.Sprintf("%d", u.ConnLimit))
		}
	}
	return b.Bytes(), secrets, nil
}

func WriteSecretFileAtomic(dir, name string, data []byte) (string, error) {
	if name == "" || filepath.Base(name) != name {
		return "", fmt.Errorf("v6core: invalid secret filename")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, ".secret-*.")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if err = os.Chmod(tmp, 0600); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, name)
	if err = os.Rename(tmp, dst); err != nil {
		return "", err
	}
	_ = os.Chmod(dst, 0600)
	ok = true
	return dst, nil
}

func ResolveInboundCert(dir string, cert CertSpec, resolver CertResolver) (*ResolvedCert, error) {
	mode := strings.ToLower(strings.TrimSpace(cert.Mode))
	if mode == "" {
		mode = "file"
	}
	switch mode {
	case "file":
		if cert.CertPath == "" || cert.KeyPath == "" {
			return nil, fmt.Errorf("v6core: certificate paths are required")
		}
		pair, err := tls.LoadX509KeyPair(cert.CertPath, cert.KeyPath)
		if err != nil {
			return nil, fmt.Errorf("v6core: invalid certificate files: %w", err)
		}
		if len(pair.Certificate) == 0 {
			return nil, fmt.Errorf("v6core: certificate chain is empty")
		}
		leaf, err := x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			return nil, fmt.Errorf("v6core: invalid leaf certificate")
		}
		data, err := os.ReadFile(cert.CertPath)
		if err != nil {
			return nil, err
		}
		keyPEM, err := os.ReadFile(cert.KeyPath)
		if err != nil {
			return nil, err
		}
		return &ResolvedCert{CertPath: cert.CertPath, KeyPath: cert.KeyPath, KeyPEM: append([]byte(nil), keyPEM...), NotAfter: leaf.NotAfter, Digest: certDigest(data, keyPEM)}, nil
	case "self":
		pair, err := tls.X509KeyPair(cert.CertPEM, cert.KeyPEM)
		if err != nil {
			return nil, fmt.Errorf("v6core: invalid inline certificate")
		}
		return writeResolvedCert(dir, "self_cert.pem", "self_key.pem", pair, cert.CertPEM)
	case "acme":
		if resolver == nil {
			return nil, &core.CertPendingError{Identifier: cert.Identifier}
		}
		pair, ok := resolver.Certificate(cert.Identifier)
		if !ok || pair == nil {
			return nil, &core.CertPendingError{Identifier: cert.Identifier}
		}
		certPEM, _, err := encodeCertificate(pair)
		if err != nil {
			return nil, err
		}
		return writeResolvedCert(dir, "acme_cert.pem", "acme_key.pem", *pair, certPEM)
	default:
		return nil, fmt.Errorf("v6core: unsupported certificate mode")
	}
}
func encodeCertificate(pair *tls.Certificate) ([]byte, []byte, error) {
	if len(pair.Certificate) == 0 || pair.PrivateKey == nil {
		return nil, nil, fmt.Errorf("v6core: incomplete certificate")
	}
	var cert bytes.Buffer
	for _, der := range pair.Certificate {
		if err := pem.Encode(&cert, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
			return nil, nil, err
		}
	}
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		return nil, nil, err
	}
	return cert.Bytes(), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), nil
}
func writeResolvedCert(dir, certName, keyName string, pair tls.Certificate, certPEM []byte) (*ResolvedCert, error) {
	if len(pair.Certificate) == 0 {
		return nil, fmt.Errorf("v6core: certificate chain is empty")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("v6core: invalid leaf certificate")
	}
	cp, err := WriteSecretFileAtomic(dir, certName, certPEM)
	if err != nil {
		return nil, err
	}
	kpem, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		return nil, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kpem})
	kp, err := WriteSecretFileAtomic(dir, keyName, keyPEM)
	if err != nil {
		return nil, err
	}
	return &ResolvedCert{CertPath: cp, KeyPath: kp, KeyPEM: keyPEM, NotAfter: leaf.NotAfter, Digest: certDigest(certPEM, keyPEM)}, nil
}
func certDigest(certPEM, keyPEM []byte) string {
	h := sha256.New()
	h.Write(certPEM)
	h.Write([]byte("\n"))
	h.Write(keyPEM)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func PrepareSecretFiles(dir string, files []SecretFile) ([]string, error) {
	args := make([]string, 0, len(files)*2)
	for _, f := range files {
		if f.Flag == "" || f.Name == "" {
			return nil, fmt.Errorf("v6core: invalid secret file")
		}
		p, err := WriteSecretFileAtomic(dir, f.Name, f.Content)
		if err != nil {
			return nil, err
		}
		args = append(args, f.Flag, p)
	}
	return args, nil
}
