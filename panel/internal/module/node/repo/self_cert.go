package repo

// 节点自签证书（node_self_certs 表）的数据访问。

import (
	"context"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/model"
)

// SelfCertOfNode 取节点的自签证书；没有返回 found=false。
func (r *Repo) SelfCertOfNode(ctx context.Context, nodeID uuid.UUID) (model.NodeSelfCert, bool, error) {
	var rows []model.NodeSelfCert
	err := r.d.Conn(ctx).Raw(`
		SELECT node_id, identifier, cert_pem, key_sealed, fingerprint, not_after, created_at
		  FROM node_self_certs WHERE node_id = ?`, nodeID).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return model.NodeSelfCert{}, false, err
	}
	return rows[0], true, nil
}

// SelfCertsByNodes 批量取自签证书（配置文档用）。
func (r *Repo) SelfCertsByNodes(ctx context.Context, nodeIDs []uuid.UUID) ([]model.NodeSelfCert, error) {
	if len(nodeIDs) == 0 {
		return nil, nil
	}
	var rows []model.NodeSelfCert
	err := r.d.Conn(ctx).Raw(`
		SELECT node_id, identifier, cert_pem, key_sealed, fingerprint, not_after, created_at
		  FROM node_self_certs WHERE node_id IN ?`, nodeIDs).Scan(&rows).Error
	return rows, err
}

// UpsertSelfCert 写入或覆盖节点的自签证书（重签时覆盖）。
func (r *Repo) UpsertSelfCert(ctx context.Context, c *model.NodeSelfCert) error {
	return r.d.Conn(ctx).Exec(`
		INSERT INTO node_self_certs (node_id, identifier, cert_pem, key_sealed, fingerprint, not_after)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (node_id) DO UPDATE
		   SET identifier = EXCLUDED.identifier, cert_pem = EXCLUDED.cert_pem, key_sealed = EXCLUDED.key_sealed,
		       fingerprint = EXCLUDED.fingerprint, not_after = EXCLUDED.not_after, created_at = now()`,
		c.NodeID, c.Identifier, c.CertPEM, c.KeySealed, c.Fingerprint, c.NotAfter).Error
}
