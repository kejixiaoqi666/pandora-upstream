-- +goose Up
-- 工单状态收成两种：open（未解决）与 resolved（已解决）。2026-11-20 用户定：「应该只有已解决，未解决，工单关闭就是已解决，过期 3 天就是自动关闭」。
--
-- 映射：open / pending_user / pending_agent / escalated → open；resolved / closed → resolved。
--   closed_reason 保留语义（user_closed 用户关闭 / withdrawn 撤回 / agent_closed 客服 / auto_closed 自动），原来没有原因的 resolved 记 agent_closed；
--   升级不再是状态，只看 escalated_at（升级过的单状态仍是 open）。
--
-- 锁与耗时：tickets 全表 UPDATE 加重建 CHECK 与两个部分索引，行数与工单数成正比（线上 426 张，毫秒级）；拿 ACCESS EXCLUSIVE 短暂挡住工单读写。
-- 预检：SELECT status, count(*) FROM tickets GROUP BY 1;（迁移前后总数必须一致）；
--       SELECT count(*) FROM tickets WHERE status NOT IN ('resolved','closed') AND (resolved_at IS NOT NULL OR closed_at IS NOT NULL);（重开过的单两列本应已清空，非 0 也会被下面的 UPDATE 清掉）。
-- 失败回滚：整个迁移在一个事务里，失败即全部回滚，库保持 6 状态；修好后重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

ALTER TABLE tickets DROP CONSTRAINT tickets_status_check;
ALTER TABLE tickets DROP CONSTRAINT tickets_closed_shape;
ALTER TABLE tickets DROP CONSTRAINT tickets_closed_note_needs_closed;
ALTER TABLE tickets DROP CONSTRAINT tickets_resolved_has_time;
ALTER TABLE tickets DROP CONSTRAINT tickets_escalated_has_time;
DROP INDEX tickets_sla_idx;
DROP INDEX tickets_auto_close_idx;

-- 已解决：resolved 与 closed 合并，缺的时间与原因补齐（右边都是改前的值）
UPDATE tickets
   SET status        = 'resolved',
       resolved_at   = coalesce(resolved_at, closed_at, updated_at),
       closed_at     = coalesce(closed_at, resolved_at, updated_at),
       closed_reason = coalesce(closed_reason, 'agent_closed')
 WHERE status IN ('resolved', 'closed');

-- 未解决：其余四种；重开过的单本就没有这四列，这里再保一道。
-- open 也在条件里（P3.4 审查后补，2026-11-30）：手工改过库、status = open 却带着解决时间的单，原来会撞下面的 tickets_resolved_shape，
-- 升级停在本迁移。已跑过本迁移的库不重跑，不受影响。
UPDATE tickets
   SET status        = 'open',
       resolved_at   = NULL,
       closed_at     = NULL,
       closed_reason = NULL,
       closed_note   = NULL
 WHERE status IN ('open', 'pending_user', 'pending_agent', 'escalated');

ALTER TABLE tickets ADD CONSTRAINT tickets_status_check CHECK (status IN ('open', 'resolved'));
-- 已解决一定有解决时间、解决（关闭）时间与原因；未解决三者都没有
ALTER TABLE tickets ADD CONSTRAINT tickets_resolved_shape
  CHECK ((status = 'resolved') = (resolved_at IS NOT NULL)
     AND (status = 'resolved') = (closed_at IS NOT NULL)
     AND (status = 'resolved') = (closed_reason IS NOT NULL));
ALTER TABLE tickets ADD CONSTRAINT tickets_closed_note_needs_resolved CHECK (closed_note IS NULL OR status = 'resolved');

-- SLA 扫描：只有未解决、从没响应过、没升级过的单
CREATE INDEX tickets_sla_idx ON tickets (sla_first_response_due)
  WHERE first_responded_at IS NULL AND escalated_at IS NULL AND status = 'open';
-- 自动关闭扫描：未解决的单按最后更新时间
CREATE INDEX tickets_auto_close_idx ON tickets (updated_at, id) WHERE status = 'open';

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

-- 不可完全还原：6 状态合并成 2 状态后，等待用户 / 等待客服 / 升级 / 原来的 resolved 已无从区分。
-- 退回时：已解决的单一律还原成 closed（保留原因与时间）；未解决的单一律是 open（升级过的看 escalated_at，状态不回 escalated）。
ALTER TABLE tickets DROP CONSTRAINT tickets_status_check;
ALTER TABLE tickets DROP CONSTRAINT tickets_resolved_shape;
ALTER TABLE tickets DROP CONSTRAINT tickets_closed_note_needs_resolved;
DROP INDEX tickets_sla_idx;
DROP INDEX tickets_auto_close_idx;

UPDATE tickets SET status = 'closed' WHERE status = 'resolved';

ALTER TABLE tickets ADD CONSTRAINT tickets_status_check
  CHECK (status IN ('open', 'pending_user', 'pending_agent', 'escalated', 'resolved', 'closed'));
ALTER TABLE tickets ADD CONSTRAINT tickets_closed_shape
  CHECK ((status = 'closed') = (closed_at IS NOT NULL) AND (status = 'closed') = (closed_reason IS NOT NULL));
ALTER TABLE tickets ADD CONSTRAINT tickets_closed_note_needs_closed CHECK (closed_note IS NULL OR status = 'closed');
ALTER TABLE tickets ADD CONSTRAINT tickets_resolved_has_time CHECK (status <> 'resolved' OR resolved_at IS NOT NULL);
ALTER TABLE tickets ADD CONSTRAINT tickets_escalated_has_time CHECK (status <> 'escalated' OR escalated_at IS NOT NULL);

CREATE INDEX tickets_sla_idx ON tickets (sla_first_response_due)
  WHERE first_responded_at IS NULL AND escalated_at IS NULL AND status NOT IN ('resolved', 'closed', 'escalated');
CREATE INDEX tickets_auto_close_idx ON tickets (updated_at, id) WHERE status = 'pending_user';
