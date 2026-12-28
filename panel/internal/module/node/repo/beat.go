package repo

// 一拍心跳的落库。心跳是面板上最高频的写路径（每台机器约 30 秒一拍），所以整拍只发一条语句、提交一次：
// 实例心跳时间、这台机器自己的节点运行状态、服务器心跳时间、nodes 上合并的运行状态、机器指标点，各是一个写 CTE。

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
)

// BeatWrite 是一拍心跳要落库的内容。
type BeatWrite struct {
	ServerID uuid.UUID
	// InstanceID 是上报的那台机器；uuid.Nil 表示这条会话没有实例（实例的两项不写）
	InstanceID uuid.UUID
	At         time.Time
	// InstanceStaleBefore：实例心跳时间不早于它就不写（读路径上的写，没必要每拍写）
	InstanceStaleBefore time.Time
	// Rows 是节点运行状态，节点 id 不重复（调用方去重）；不属于这台服务器或已删除的节点由 SQL 条件忽略
	Rows []NodeRuntimeRow
	// Metric 是这一拍带的机器指标点；nil 表示没带
	Metric *MetricRow
}

// BeatResult 是一拍心跳落库的结果。
type BeatResult struct {
	// Found 为 false 表示服务器不存在或已删除（心跳时间没写）
	Found bool
	// Prev 是写之前的服务器心跳时间，给「离线 → 在线」翻转判断用
	Prev *time.Time
	// Changed 是 nodes 上运行状态、证书或 REALITY 自测结果真的变了的节点 id
	Changed []uuid.UUID
}

// RecordBeat 用一条语句记一拍心跳：
//   - 服务器的最后心跳时间每拍写（离线 → 在线的翻转与下发判定靠它），返回写之前的值；
//   - 实例的最后心跳时间只在库里的值早于 InstanceStaleBefore 时写；
//   - 这台机器自己的节点运行状态（server_instance_nodes）只在状态或原因变了时写，runtime_state_at 只在变化时前进；
//   - nodes 上合并的那份：runtime_state_at 只在状态、原因或占用节点真的变了时前进，cert_state_at 只在证书状态变了时前进
//     （证书各项全空时清成 NULL），runtime_reason_node_id 只保留同一台服务器上未删除的占用节点 id；一项都没变的节点不写；
//   - 指标点记上是哪台机器报的（instance_id，00227；没有实例 id 时为空），同一服务器同一时刻已有就丢弃（表只追加）；
//     服务器行不存在时不记（免得外键报错让整拍失败）。
//
// 各写 CTE 看的是同一份快照、互不依赖；任何一项失败整拍都不落（下一拍再写）。
// 用 jsonb_to_recordset 传一批行：GORM 会把切片参数展开成逗号列表，unnest(?::uuid[]) 这类写法传不了数组。
func (r *Repo) RecordBeat(ctx context.Context, w BeatWrite) (BeatResult, error) {
	rows := w.Rows
	if rows == nil {
		rows = []NodeRuntimeRow{}
	}
	payload, err := json.Marshal(rows)
	if err != nil {
		return BeatResult{}, err
	}
	metrics := []*MetricRow{}
	if w.Metric != nil {
		metrics = append(metrics, w.Metric)
	}
	metricPayload, err := json.Marshal(metrics)
	if err != nil {
		return BeatResult{}, err
	}
	var inst any
	if w.InstanceID != uuid.Nil {
		inst = w.InstanceID
	}
	var out []struct {
		Found   bool       `gorm:"column:found"`
		Prev    *time.Time `gorm:"column:prev"`
		Changed string     `gorm:"column:changed"`
	}
	err = r.d.Conn(ctx).Raw(`WITH v AS MATERIALIZED (
  SELECT x.id, x.status, x.reason, o.id AS reason_node_id,
         x.cert_identifier, x.cert_not_after, x.cert_error_code, x.cert_error_detail, x.cert_next_attempt_at,
         x.reality_checked_at, x.reality_error_code, x.reality_tls13, x.reality_hybrid_ok, x.reality_group, x.reality_h2,
         x.reality_handshake_ms
  FROM jsonb_to_recordset(CAST(@rows AS jsonb)) AS x(
    id uuid, status text, reason text, reason_node_id uuid,
    cert_identifier text, cert_not_after timestamptz, cert_error_code text, cert_error_detail text, cert_next_attempt_at timestamptz,
    reality_checked_at timestamptz, reality_error_code text, reality_tls13 boolean, reality_hybrid_ok boolean,
    reality_group integer, reality_h2 boolean, reality_handshake_ms integer
  )
  LEFT JOIN nodes o ON o.id = x.reason_node_id AND o.server_id = @server AND o.deleted_at IS NULL
), inst AS (
  UPDATE server_instances SET last_heartbeat_at = CAST(@at AS timestamptz)
   WHERE id = CAST(@inst AS uuid)
     AND (last_heartbeat_at IS NULL OR last_heartbeat_at <= CAST(@inst_stale AS timestamptz))
), inst_nodes AS (
  INSERT INTO server_instance_nodes AS s (instance_id, node_id, runtime_status, runtime_reason, runtime_state_at)
  SELECT CAST(@inst AS uuid), v.id, v.status, v.reason, CAST(@at AS timestamptz)
    FROM v
    JOIN nodes n ON n.id = v.id AND n.server_id = @server AND n.deleted_at IS NULL AND n.serving_status <> 'retired'
   WHERE CAST(@inst AS uuid) IS NOT NULL
  ON CONFLICT (instance_id, node_id) DO UPDATE SET
    runtime_status = EXCLUDED.runtime_status, runtime_reason = EXCLUDED.runtime_reason,
    runtime_state_at = EXCLUDED.runtime_state_at
  WHERE ROW(s.runtime_status, s.runtime_reason) IS DISTINCT FROM ROW(EXCLUDED.runtime_status, EXCLUDED.runtime_reason)
), srv AS (
  UPDATE servers SET last_heartbeat_at = CAST(@at AS timestamptz) WHERE id = @server AND deleted_at IS NULL
  RETURNING old.last_heartbeat_at AS prev
), changed AS (
  UPDATE nodes n SET
    runtime_status = v.status,
    runtime_reason = v.reason,
    runtime_reason_node_id = v.reason_node_id,
    runtime_state_at = CASE
      WHEN ROW(n.runtime_status, n.runtime_reason, n.runtime_reason_node_id)
           IS DISTINCT FROM ROW(v.status, v.reason, v.reason_node_id)
      THEN CAST(@at AS timestamptz) ELSE n.runtime_state_at END,
    cert_identifier = v.cert_identifier,
    cert_not_after = v.cert_not_after,
    cert_error_code = v.cert_error_code,
    cert_error_detail = v.cert_error_detail,
    cert_next_attempt_at = v.cert_next_attempt_at,
    cert_state_at = CASE
      WHEN ROW(n.cert_identifier, n.cert_not_after, n.cert_error_code, n.cert_error_detail, n.cert_next_attempt_at)
           IS DISTINCT FROM ROW(v.cert_identifier, v.cert_not_after, v.cert_error_code, v.cert_error_detail, v.cert_next_attempt_at)
      THEN CASE
        WHEN v.cert_identifier IS NULL AND v.cert_not_after IS NULL AND v.cert_error_code IS NULL
             AND v.cert_error_detail IS NULL AND v.cert_next_attempt_at IS NULL
        THEN NULL
        ELSE CAST(@at AS timestamptz)
      END
      ELSE n.cert_state_at
    END,
    reality_checked_at = v.reality_checked_at,
    reality_error_code = v.reality_error_code,
    reality_tls13 = v.reality_tls13,
    reality_hybrid_ok = v.reality_hybrid_ok,
    reality_group = v.reality_group,
    reality_h2 = v.reality_h2,
    reality_handshake_ms = v.reality_handshake_ms
  FROM v
  WHERE n.id = v.id AND n.server_id = @server AND n.deleted_at IS NULL
    -- 退役节点的运行状态由退役那一刻清空并保持为空（nodes_retired_runtime_shape）；旧节点端或竞态再报也不写回
    AND n.serving_status <> 'retired'
    AND (
      ROW(n.runtime_status, n.runtime_reason, n.runtime_reason_node_id)
          IS DISTINCT FROM ROW(v.status, v.reason, v.reason_node_id)
      OR ROW(n.cert_identifier, n.cert_not_after, n.cert_error_code, n.cert_error_detail, n.cert_next_attempt_at)
          IS DISTINCT FROM ROW(v.cert_identifier, v.cert_not_after, v.cert_error_code, v.cert_error_detail, v.cert_next_attempt_at)
      OR ROW(n.reality_checked_at, n.reality_error_code, n.reality_tls13, n.reality_hybrid_ok, n.reality_group, n.reality_h2,
             n.reality_handshake_ms)
          IS DISTINCT FROM ROW(v.reality_checked_at, v.reality_error_code, v.reality_tls13, v.reality_hybrid_ok, v.reality_group,
             v.reality_h2, v.reality_handshake_ms)
    )
  RETURNING n.id
), metric AS (
  INSERT INTO node_metrics
    (server_id, instance_id, recorded_at, cpu_bp, mem_used_bytes, mem_total_bytes, disk_used_bytes, disk_total_bytes,
     load1_cp, load5_cp, load15_cp, net_rx_bytes, net_tx_bytes, tcp_conns, uptime_sec, partial,
     process_rss_bytes, process_cpu_bp, process_goroutines)
  SELECT @server, CAST(@inst AS uuid), m.recorded_at, m.cpu_bp, m.mem_used_bytes, m.mem_total_bytes, m.disk_used_bytes, m.disk_total_bytes,
         m.load1_cp, m.load5_cp, m.load15_cp, m.net_rx_bytes, m.net_tx_bytes, m.tcp_conns, m.uptime_sec, m.partial,
         m.process_rss_bytes, m.process_cpu_bp, m.process_goroutines
    FROM jsonb_to_recordset(CAST(@metric AS jsonb)) AS m(
      recorded_at timestamptz, cpu_bp integer, mem_used_bytes bigint, mem_total_bytes bigint,
      disk_used_bytes bigint, disk_total_bytes bigint, load1_cp integer, load5_cp integer, load15_cp integer,
      net_rx_bytes bigint, net_tx_bytes bigint, tcp_conns integer, uptime_sec bigint, partial boolean,
      process_rss_bytes bigint, process_cpu_bp integer, process_goroutines integer)
   WHERE EXISTS (SELECT 1 FROM servers WHERE id = @server)
  ON CONFLICT (server_id, recorded_at) DO NOTHING
)
SELECT EXISTS (SELECT 1 FROM srv) AS found,
       (SELECT prev FROM srv) AS prev,
       coalesce((SELECT string_agg(CAST(id AS text), ',') FROM changed), '') AS changed`,
		map[string]any{
			"rows": string(payload), "metric": string(metricPayload), "server": w.ServerID, "inst": inst,
			"at": w.At, "inst_stale": w.InstanceStaleBefore,
		}).Scan(&out).Error
	if err != nil {
		return BeatResult{}, err
	}
	res := BeatResult{Changed: []uuid.UUID{}}
	if len(out) == 0 {
		return res, nil
	}
	res.Found, res.Prev = out[0].Found, out[0].Prev
	if out[0].Changed != "" {
		for _, s := range strings.Split(out[0].Changed, ",") {
			id, err := uuid.Parse(s)
			if err != nil {
				return BeatResult{}, err
			}
			res.Changed = append(res.Changed, id)
		}
	}
	return res, nil
}
