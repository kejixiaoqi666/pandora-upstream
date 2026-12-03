package model

import (
	"time"

	"github.com/google/uuid"
)

// NodeSelfCert 是 node_self_certs 表的一行（迁移 00095）：cert_mode=self 的节点的长期自签证书。
// KeySealed 是私钥（PKCS#8 DER）经 Sealer 封存（AAD "node_self_cert:<节点 id>"）；Fingerprint 是证书 DER 的 SHA-256 小写 hex。
type NodeSelfCert struct {
	NodeID      uuid.UUID `gorm:"column:node_id;type:uuid;primaryKey"`
	Identifier  string    `gorm:"column:identifier"`
	CertPEM     string    `gorm:"column:cert_pem"`
	KeySealed   []byte    `gorm:"column:key_sealed"`
	Fingerprint string    `gorm:"column:fingerprint"`
	NotAfter    time.Time `gorm:"column:not_after"`
	CreatedAt   time.Time `gorm:"column:created_at"`
}

// TableName 固定表名。
func (NodeSelfCert) TableName() string { return "node_self_certs" }
