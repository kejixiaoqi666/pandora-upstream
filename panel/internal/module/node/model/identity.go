package model

// 节点通道身份相关表（迁移 00020_node_identity.sql）。

import (
	"time"

	"github.com/google/uuid"
)

// BootstrapToken 是 bootstrap_tokens 表的一行（只存令牌哈希）。
type BootstrapToken struct {
	ID            uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	ServerID      uuid.UUID  `gorm:"column:server_id;type:uuid"`
	TokenSHA256   string     `gorm:"column:token_sha256"`
	ExpiresAt     time.Time  `gorm:"column:expires_at"`
	UsedAt        *time.Time `gorm:"column:used_at"`
	UsedRequestID *string    `gorm:"column:used_request_id"`
	// VoidedAt 是吊销身份、退役或删除服务器时作废未用令牌的时刻；作废后不能再用于接入
	VoidedAt *time.Time `gorm:"column:voided_at"`
	IssuedBy *uuid.UUID `gorm:"column:issued_by;type:uuid"`
	// JoinInstance 为真是「加一台机器」：接入后新增一个实例，不动这台服务器已有的身份；为假是重新接入，取代全部旧身份
	JoinInstance bool      `gorm:"column:join_instance"`
	CreatedAt    time.Time `gorm:"column:created_at"`
}

// TableName 固定表名。
func (BootstrapToken) TableName() string { return "bootstrap_tokens" }

// ServerIdentity 是 server_identities 表的一行：一张签发给服务器的客户端证书。
type ServerIdentity struct {
	ID       uuid.UUID `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	ServerID uuid.UUID `gorm:"column:server_id;type:uuid"`
	// InstanceID 是这份身份属于哪台机器：续期沿用，接入时新建（加机器）或用主实例（id 等于服务器 id）
	InstanceID      uuid.UUID  `gorm:"column:instance_id;type:uuid"`
	Seq             int32      `gorm:"column:seq"`
	CertSerial      string     `gorm:"column:cert_serial"`
	SPKISHA256      string     `gorm:"column:spki_sha256"`
	CertPEM         string     `gorm:"column:cert_pem"`
	Source          string     `gorm:"column:source"`
	EnrollTokenID   *uuid.UUID `gorm:"column:enroll_token_id;type:uuid"`
	EnrollRequestID *string    `gorm:"column:enroll_request_id"`
	Status          string     `gorm:"column:status"` // pending、active、superseded、revoked
	// ActivatedAt 是成为 active 的时刻：接入签发的即签发时刻，续期签出的在第一次建流转正时写；pending 为空
	ActivatedAt   *time.Time `gorm:"column:activated_at"`
	IssuedAt      time.Time  `gorm:"column:issued_at"`
	ExpiresAt     time.Time  `gorm:"column:expires_at"`
	SupersededAt  *time.Time `gorm:"column:superseded_at"`
	RevokedAt     *time.Time `gorm:"column:revoked_at"`
	RevokedReason *string    `gorm:"column:revoked_reason"`
	CreatedAt     time.Time  `gorm:"column:created_at;default:now()"`
}

// TableName 固定表名。
func (ServerIdentity) TableName() string { return "server_identities" }

// ServerInstance 是 server_instances 表的一行：一台服务器下的一台真实机器。主实例的 id 等于服务器 id。
type ServerInstance struct {
	ID       uuid.UUID `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	ServerID uuid.UUID `gorm:"column:server_id;type:uuid"`
	RemoteIP *string   `gorm:"column:remote_ip"`
	// RemoteViaProxy 为真表示 RemoteIP 是接入时经过的代理（CDN 边缘），不是机器的地址
	RemoteViaProxy  bool       `gorm:"column:remote_via_proxy"`
	Hostname        *string    `gorm:"column:hostname"`
	OSName          *string    `gorm:"column:os_name"`
	Architecture    *string    `gorm:"column:architecture"`
	AgentVersion    *string    `gorm:"column:agent_version"`
	BinarySHA256    *string    `gorm:"column:binary_sha256"`
	LastHeartbeatAt *time.Time `gorm:"column:last_heartbeat_at"`
	CreatedAt       time.Time  `gorm:"column:created_at;default:now()"`
}

// TableName 固定表名。
func (ServerInstance) TableName() string { return "server_instances" }
