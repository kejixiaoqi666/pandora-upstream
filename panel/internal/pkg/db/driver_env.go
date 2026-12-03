package db

import (
	"os"

	"go.uber.org/zap"
)

// driverEnv 登记 pgx 自己读、绕过 PANDORA_ 配置层的环境变量（deps-upgrade skill 第 4 节）。
// PGSSLCERTMODE：pgx 5.13 起读，设成空值或非法值时连接串解析失败，serve、worker、migrate 都连不上库；
// 连接串（PANDORA_DATABASE_URL / PANDORA_DATABASE_MIGRATION_URL）里写了 sslcertmode 时以连接串为准。
var driverEnv = []string{"PGSSLCERTMODE"}

// WarnDriverEnv 对已设置的登记变量各告警一次；显式的空值也算设置。只记变量名，不记值。
func WarnDriverEnv(l *zap.Logger) {
	for _, name := range driverEnv {
		if _, ok := os.LookupEnv(name); ok {
			l.Warn("数据库驱动会读这个环境变量，它不经 PANDORA_ 配置；空值或非法值会让连库失败，连接串里的同名参数优先",
				zap.String("env", name))
		}
	}
}
