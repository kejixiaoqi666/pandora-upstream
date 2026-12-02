package repo

import (
	"context"
	"strings"

	"github.com/aegispanel/aegis/internal/pkg/db"
)

// awaitingAgentCond 是「等客服处理」：最后一条非系统消息不是客服发的（没有公开消息也算）。
// 状态收成未解决 / 已解决后，原来的「等待客服 / 等待用户」靠它区分；写在 t 别名的 tickets 行上。
const awaitingAgentCond = `(SELECT lm.author_kind FROM ticket_messages lm
   WHERE lm.ticket_id = t.id AND lm.author_kind <> 'system'
   ORDER BY lm.created_at DESC, lm.id DESC LIMIT 1) IS DISTINCT FROM 'agent'`

// buildQueueWhere 拼后台队列 WHERE 子句与参数（用户输入只走占位符）。
func buildQueueWhere(f QueueFilter) (string, []any) {
	var parts []string
	var args []any

	if len(f.Statuses) > 0 {
		parts = append(parts, "t.status IN ?")
		args = append(args, f.Statuses)
	}
	if f.Priority != "" {
		parts = append(parts, "t.priority = ?")
		args = append(args, f.Priority)
	}
	if f.Category != "" {
		parts = append(parts, "t.category = ?")
		args = append(args, f.Category)
	}
	if f.Query != "" {
		pat := db.ContainsPattern(f.Query)
		// 正文取当前展示的版本（编辑后的新正文；撤回的不参与）
		q := "(t.ticket_no ILIKE ? ESCAPE '\\' OR t.subject ILIKE ? ESCAPE '\\'" +
			" OR EXISTS (SELECT 1 FROM ticket_messages m LEFT JOIN ticket_message_revisions r ON r.message_id = m.id" +
			" WHERE m.ticket_id = t.id AND coalesce(r.withdrawn, false) = false AND coalesce(r.body, m.body) ILIKE ? ESCAPE '\\')"
		args = append(args, pat, pat, pat)
		if len(f.UserIDs) > 0 {
			q += " OR t.user_id IN ?"
			args = append(args, f.UserIDs)
		}
		q += ")"
		parts = append(parts, q)
	}
	if f.OnlyBreached {
		parts = append(parts, "t.first_responded_at IS NULL AND t.sla_first_response_due < ? AND t.status = 'open'")
		args = append(args, f.Now)
	}
	if f.AwaitingAgent {
		parts = append(parts, "t.status = 'open' AND "+awaitingAgentCond)
	}
	if len(parts) == 0 {
		return "true", nil
	}
	return strings.Join(parts, " AND "), args
}

// queueOrder 是后台队列的排序：升级的最前，再按优先级、建单时间、id。
const queueOrder = `(t.status = 'open' AND t.escalated_at IS NOT NULL) DESC,
          CASE t.priority WHEN 'urgent' THEN 0 WHEN 'high' THEN 1 WHEN 'normal' THEN 2 ELSE 3 END,
          t.created_at, t.id`

// recentOrder 是「最近动过的在前」：按最后一条消息时间倒序（没有消息按建单时间），已解决、全部与搜索用。
const recentOrder = `coalesce((SELECT max(m.created_at) FROM ticket_messages m WHERE m.ticket_id = t.id), t.created_at) DESC, t.id DESC`

// Queue 后台队列：缺省升级的最前，再按优先级、建单时间、id；f.Recent 时按最后消息时间倒序。统计数全部消息。返回本页与总数。
func (r *Repo) Queue(ctx context.Context, f QueueFilter) ([]TicketRow, int64, error) {
	where, args := buildQueueWhere(f)
	order := queueOrder
	outerOrder := queueOrder
	if f.Recent {
		order = recentOrder
		// 外层只对这一页重排：用已算好的 last_reply_at，不再回表
		outerOrder = `last_reply_at DESC, t.id DESC`
	}
	conn := r.d.Conn(ctx)

	var total int64
	if err := conn.Raw("SELECT count(*) FROM tickets t WHERE "+where, args...).Scan(&total).Error; err != nil {
		return nil, 0, mapErr(err)
	}

	listArgs := append([]any{}, args...)
	listArgs = append(listArgs, f.Limit, f.Offset)
	var rows []TicketRow
	// 先按排序取出本页的工单，再只对这一页做消息统计：LATERAL 放在 LIMIT 之前会对全部命中行各跑一遍。
	sql := `WITH page AS MATERIALIZED (
  SELECT t.* FROM tickets t
   WHERE ` + where + `
   ORDER BY ` + order + `
   LIMIT ? OFFSET ?
)
SELECT t.*, coalesce(m.cnt, 0) AS message_count, coalesce(m.last_at, t.created_at) AS last_reply_at,
       coalesce(lk.author_kind, '') AS last_author_kind
  FROM page t
  LEFT JOIN LATERAL (
    SELECT count(*)::int AS cnt, max(created_at) AS last_at FROM ticket_messages WHERE ticket_id = t.id
  ) m ON true
  LEFT JOIN LATERAL (
    SELECT author_kind FROM ticket_messages
     WHERE ticket_id = t.id AND author_kind <> 'system'
     ORDER BY created_at DESC, id DESC LIMIT 1
  ) lk ON true
 ORDER BY ` + outerOrder
	if err := conn.Raw(sql, listArgs...).Scan(&rows).Error; err != nil {
		return nil, 0, mapErr(err)
	}
	if rows == nil {
		rows = []TicketRow{}
	}
	return rows, total, nil
}
