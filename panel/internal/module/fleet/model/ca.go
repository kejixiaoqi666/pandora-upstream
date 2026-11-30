package model

import "time"

// NodeCA 是 node_ca 表的唯一一行（ID 恒为 1）。
type NodeCA struct {
	ID      int16  `gorm:"column:id;primaryKey"`
	CertPEM string `gorm:"column:cert_pem"`
	// KeySealed 是封存后的 PKCS#8 私钥
	KeySealed  []byte    `gorm:"column:key_sealed"`
	SPKISHA256 string    `gorm:"column:spki_sha256"`
	CreatedAt  time.Time `gorm:"column:created_at"`
}

// TableName 固定表名。
func (NodeCA) TableName() string { return "node_ca" }
