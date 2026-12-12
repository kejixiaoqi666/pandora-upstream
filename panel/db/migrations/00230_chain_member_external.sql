-- +goose Up
-- 链式组外部落地：成员除了选自己的落地节点（landing_node_id，面板在落地服务器上自动开内部链路），
-- 也可以直接填一个外部出站（external_outbound，{"type": …, "settings": {…}}，口径同 node_outbounds），
-- 入口节点认到这个成员的凭据就经这个出站出去；外部成员不建内部链路（link_node_id / link_port 恒空）。
-- 两种二选一，由 chain_members_landing_shape 钉住；类型白名单与 settings 校验在 node 服务层（只有 node 的 repo 读写这张表）。
-- 上一个 Release 的程序照常能跑：它只插带 landing_node_id 的行（满足新 CHECK），读到外部成员时 landing_node_id 扫成零值，
-- 下发与订阅的 SQL 都按 link_node_id / landing_node_id JOIN，外部成员被跳过（只是不生效，不报错）。
--
-- 锁与耗时：chain_members 拿 ACCESS EXCLUSIVE；加可空列只改目录，去 NOT NULL 只改目录，加 CHECK 扫一遍全表（行数 = 全部链式组成员，
--   每组上限 50，后台手工维护的小表），毫秒级。
--   预检：SELECT count(*) FROM chain_members;
--   失败回滚：整个迁移一个事务，任一步失败（含 lock_timeout 超时）整笔回滚，库保持原样，换低峰重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

ALTER TABLE chain_members ADD COLUMN external_outbound jsonb;
ALTER TABLE chain_members ALTER COLUMN landing_node_id DROP NOT NULL;
ALTER TABLE chain_members ADD CONSTRAINT chain_members_landing_shape CHECK (
  (landing_node_id IS NOT NULL AND external_outbound IS NULL)
  OR (landing_node_id IS NULL AND external_outbound IS NOT NULL AND jsonb_typeof(external_outbound) = 'object'
      AND link_node_id IS NULL)
);

-- +goose Down
-- 还有外部成员时拒绝退回：旧结构放不下它们（landing_node_id 必填），要先在后台删掉这些成员。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM chain_members WHERE external_outbound IS NOT NULL) THEN
    RAISE EXCEPTION '还有外部落地成员，先在后台删掉它们再退回';
  END IF;
END $$;
-- +goose StatementEnd

ALTER TABLE chain_members DROP CONSTRAINT chain_members_landing_shape;
ALTER TABLE chain_members ALTER COLUMN landing_node_id SET NOT NULL;
ALTER TABLE chain_members DROP COLUMN external_outbound;
