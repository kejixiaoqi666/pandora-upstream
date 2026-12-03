package service

// 节点自签证书（cert_mode=self，迁移 00095）：面板生成一张长期自签证书（ECDSA P-256，有效期 10 年），
// 私钥经 Sealer 封存入库，证书与私钥随配置文档内联下发给节点，指纹随订阅线路下发给客户端钉扎。
// 客户端按指纹钉扎、不看名字，所以节点地址变了不重签（重签会换指纹，所有拿着旧订阅的客户端都得更新）；
// 只在节点第一次用 self 时生成。

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/module/node/protocol"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// selfCertValidity 是自签证书的有效期。
const selfCertValidity = 10 * 365 * 24 * time.Hour

var errSelfCertSealerMissing = errs.Newf(errs.Unavailable, "节点模块未装配自签证书封存器")

// selfCertDoc 是配置文档用的自签证书（私钥已解封，PEM 文本）。
type selfCertDoc struct {
	CertPEM string
	KeyPEM  string
}

func selfCertAAD(nodeID uuid.UUID) []byte { return []byte("node_self_cert:" + nodeID.String()) }

// newSelfCert 生成一张自签证书：返回证书 PEM、私钥 PKCS#8 DER、指纹与到期时间。name 是证书里的名字（域名、IP 或兜底串）。
func newSelfCert(name string, now time.Time) (certPEM string, keyDER []byte, fingerprint string, notAfter time.Time, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", nil, "", time.Time{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return "", nil, "", time.Time{}, err
	}
	notAfter = now.Add(selfCertValidity)
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if ip := net.ParseIP(name); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{name}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return "", nil, "", time.Time{}, err
	}
	keyDER, err = x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", nil, "", time.Time{}, err
	}
	sum := sha256.Sum256(der)
	certPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	return certPEM, keyDER, hex.EncodeToString(sum[:]), notAfter, nil
}

// ensureSelfCert 在节点的协议配置用到 cert_mode=self 且还没有自签证书时生成一张（节点保存时在事务里调）。
// raw 是已通过校验的协议配置；host 是节点地址（可能为空，用节点 id 兜底，名字不影响钉扎）。
func (s *Service) ensureSelfCert(ctx context.Context, nodeID uuid.UUID, nodeType, host string, raw json.RawMessage) error {
	var stored map[string]any
	if err := json.Unmarshal(raw, &stored); err != nil || stored == nil {
		return nil
	}
	if protocol.CertMode(nodeType, protocol.KernelConfig(nodeType, stored)) != protocol.CertModeSelf {
		return nil
	}
	if _, found, err := s.repo.SelfCertOfNode(ctx, nodeID); err != nil || found {
		return err
	}
	if s.echSealer == nil {
		return errSelfCertSealerMissing
	}
	name := protocol.NormalizeCertIdentifier(host)
	if name == "" {
		name = nodeID.String()
	}
	certPEM, keyDER, fp, notAfter, err := newSelfCert(name, s.now())
	if err != nil {
		return errs.Wrap(errs.Internal, err)
	}
	sealed, err := s.echSealer.Seal(keyDER, selfCertAAD(nodeID))
	if err != nil {
		return errs.Wrap(errs.Internal, err)
	}
	return s.repo.UpsertSelfCert(ctx, &model.NodeSelfCert{
		NodeID: nodeID, Identifier: name, CertPEM: certPEM, KeySealed: sealed, Fingerprint: fp, NotAfter: notAfter,
	})
}

// selfCertDocs 批量解封配置文档用的自签证书；第二个 map 是解封失败的节点与原因。
func (s *Service) selfCertDocs(ctx context.Context, nodeIDs []uuid.UUID) (map[uuid.UUID]selfCertDoc, map[uuid.UUID]string, error) {
	rows, err := s.repo.SelfCertsByNodes(ctx, nodeIDs)
	if err != nil {
		return nil, nil, err
	}
	out := make(map[uuid.UUID]selfCertDoc, len(rows))
	bad := map[uuid.UUID]string{}
	if len(rows) == 0 {
		return out, bad, nil
	}
	if s.echSealer == nil {
		return nil, nil, errSelfCertSealerMissing
	}
	for _, row := range rows {
		plain, err := s.echSealer.Open(row.KeySealed, selfCertAAD(row.NodeID))
		if err != nil {
			bad[row.NodeID] = "自签证书私钥解封失败"
			continue
		}
		keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: plain})
		out[row.NodeID] = selfCertDoc{CertPEM: row.CertPEM, KeyPEM: strings.TrimSpace(string(keyPEM)) + "\n"}
	}
	return out, bad, nil
}
