// Package repo 是 fleet 模块唯一使用 GORM 的地方：节点 CA（node_ca）与在线升级任务（server_instance_upgrades；旧表 server_upgrades 只留给上一版程序，这一版不读写）。
package repo

import "github.com/aegispanel/aegis/internal/pkg/db"

// Repo 是 fleet 的数据访问。
type Repo struct {
	d *db.DB
}

// New 构造 Repo。
func New(d *db.DB) *Repo { return &Repo{d: d} }
