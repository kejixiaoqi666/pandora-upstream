package repo

// 订阅伪装域名（node_cover_hosts 表）的数据访问层。

import (
	"context"
	"errors"

	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/pkg/db"
)

var (
	// ErrCoverHostTaken 表示这个伪装域名已被同一地址族的别的地址占用（node_cover_hosts_cover_v4_key / _v6_key）。
	ErrCoverHostTaken = errors.New("node: 伪装域名已被占用")
	// ErrCoverHostCheck 表示地址或伪装域名不满足库 CHECK 约束（23514）。
	ErrCoverHostCheck = errors.New("node: 伪装域名数据不满足库约束")
)

var coverErrs = db.ConstraintErrors{
	ByCode: map[string]error{db.CodeUnique: ErrCoverHostTaken, db.CodeCheck: ErrCoverHostCheck},
}

// CoverHosts 列出全部伪装域名，按地址排序。永不为 nil。
func (r *Repo) CoverHosts(ctx context.Context) ([]model.NodeCoverHost, error) {
	var out []model.NodeCoverHost
	err := r.d.Conn(ctx).Raw(
		"SELECT address, cover_host, created_at, updated_at FROM node_cover_hosts ORDER BY address",
	).Scan(&out).Error
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []model.NodeCoverHost{}
	}
	return out, nil
}

// PutCoverHost 给地址设伪装域名（已有则改）。返回写后的行。
func (r *Repo) PutCoverHost(ctx context.Context, address, coverHost string) (model.NodeCoverHost, error) {
	var out model.NodeCoverHost
	err := r.d.Conn(ctx).Raw(`INSERT INTO node_cover_hosts (address, cover_host) VALUES (?, ?)
		ON CONFLICT (address) DO UPDATE SET cover_host = EXCLUDED.cover_host, updated_at = now()
		RETURNING address, cover_host, created_at, updated_at`, address, coverHost).Scan(&out).Error
	if err != nil {
		return model.NodeCoverHost{}, coverErrs.Map(err)
	}
	return out, nil
}

// DeleteCoverHost 删地址的伪装域名；返回是否真删了一行。
func (r *Repo) DeleteCoverHost(ctx context.Context, address string) (bool, error) {
	res := r.d.Conn(ctx).Exec("DELETE FROM node_cover_hosts WHERE address = ?", address)
	return res.RowsAffected == 1, res.Error
}
