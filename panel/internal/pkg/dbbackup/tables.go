package dbbackup

// TelemetryTables 是核心备份（每小时一次）只带表结构、不带数据的表（合并待拍板第 11 项：定时只备核心，每周一份全量是后台可选项）。
// 都是节点与客户端上报的遥测明细、由它们算出的统计，或能重新下载的数据：只用核心备份恢复后从空开始，
// 计费、余额、订阅与每订阅每天用量（subscription_usage_daily）都在核心里，不受影响。
//
// 备份命令用排除表而不是只列核心表：万一漏列，代价是备份大一点，而不是恢复后少一张业务表。
// 约束（db/migrations/backup_tables_test.go 的 PG 用例钉住）：每张都真实存在；public 下每张表要么在这里、
// 要么在用例里的核心表名单 coreTables，两边都没有或两边都有就红（新加表时要决定它归哪边）；
// 不在这里的表没有外键指向这里的表（否则恢复时建外键失败）。
var TelemetryTables = []string{
	// 访问留证（节点上报的连接记录、上报窗口、在线状态之外的明细）
	"access_daily",
	"access_gaps",
	"access_origins",
	"access_packed_daily",
	"access_relay_daily",
	"access_site_daily",
	"access_windows",
	// 分流规则审计的上报去重与命中日汇总（00178；审计名登记 audit_names 是人工维护的配置、node_routes 有外键指向它，归核心）
	"audit_daily",
	"audit_reports",
	// 流量：上报留档、节点与订阅的小时和天汇总、链式成员的小时用量（流量曲线从空开始）。
	// 防重复扣量的去重键 node_traffic_report_keys 不在这里：扣掉的配额在核心里，去重键也要在，
	// 否则恢复后节点重发确认丢失的上报会再扣一次（B1f）
	"node_traffic_reports",
	"node_traffic_hourly",
	"node_user_traffic_hourly",
	"chain_member_usage_hourly",
	// 机器指标、在线来源、设备与来源画像、服务器之间的丢包
	"node_metrics",
	"node_alive_ips",
	"node_usage_daily",
	"server_peer_loss_hourly",
	// 订阅拉取日志
	"subscription_fetch_log",
	// 用户端站内行为事件（浏览器上报的页面访问与落地；下单、付款以订单表为准，不靠它）
	"behavior_events",
	// 站点风控：事件、命中、统计（规则、案件、内部账号，以及带管理员复核结论的评分 guard_verdicts、
	// guard_sub_verdicts 这些人工维护的不在这里：只用核心备份恢复后误报标记还在，不会重新进待处理）
	"guard_events",
	"guard_hourly",
	"guard_login_sources",
	"guard_probe_daily",
	"guard_pull_daily",
	"guard_rule_hits",
	"guard_sub_rule_hits",
	// 节点防御的统计与上报去重（策略、豁免、规则这些配置不在这里）
	"node_defense_auth_sources",
	"node_defense_daily",
	"node_defense_hourly",
	"node_defense_watermarks",
	// 支付渠道定时连通测试连续没连通的记录（下一轮测试重新得出）
	"payment_provider_pings",
	// 通知与插件钩子的投递记录
	"notification_deliveries",
	"plugin_hook_deliveries",
	// 能重新下载的 IP 情报数据包
	"ip_intel_datasets",
}
