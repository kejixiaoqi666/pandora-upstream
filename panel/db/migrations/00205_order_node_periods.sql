-- +goose Up
-- order 模块：节点购买单实际买下的那一段（C2f，PR #79 补审阻塞 1，协调线程 12-01 定）。属 order 模块（docs/architecture.md 4.1）。
--
-- 删节点时按「付费段没用完的部分」退款。原来从购买单与授权现在的到期日重排付费段，后台改到期、赠送与付费续期交错时
-- 排错（买月 → 后台延长 → 续月，续的那段被排到前面、少退；赠月 → 续月 → 后台再延长，付费段被挪到末尾、多退）。
-- 现在履约时把 subscription 的 ApplyNodePurchase 实际加上的那一段（哪条授权、起止时刻）记下来，退款按它算；
-- 后台之后改到期、再送都不挪动已记的段。一张单最多一段；长期有效的授权上什么也没加的单（整单退回余额那种）没有行。
-- 只有 order 的 repo 读写（fulfilNode 插入，删节点退款读）；只插不改（deny_mutation）。
-- grant_id 不建外键：node_grants 属 subscription，彻底删除用户（purge_user_data）在 session_replication_role = replica 下
-- 删授权，外键级联不跑，会留下悬空外键、备份恢复不了（00202 文件头）；订单与这张表照常保留（账务留档），段指着的授权不在了也只是不再参与退款。
--
-- 存量回填：只从可信的事件恢复——订单（履约时刻、周期快照）与授权变更审计（audit_events 的 node.grant_create / _update / _purchase / _renew，
-- 写在履约或后台改动的同一事务里，只追加，保留 400 天以上）。恢复规则：
--   - 新开授权的单（node.grant_purchase，data.order_no 对上）：起点 = 订单履约时刻（= ApplyNodePurchase 的付款时刻），终点 = 审计里的 expires_at；
--   - 续费的单（node.grant_renew）：起点 = 同一条授权上紧挨着的上一个改到期的事件（创建、后台修改的 after、购买、续费）记下的到期时间，
--     终点 = 这条审计的 expires_at；事件按 id 排（库里 DEFAULT uuidv7() 在插入时生成，audit 的 Go 模型不填 id；插入在拿到授权行锁之后，排序即真实先后）。
--   - 核对：授权属于下单人、在买的那个节点上；一张单只对上一个事件；终点晚于起点，且与「起点 + 订单行的周期」相差不超过 4 天
--     （Go 的 AddDate 在月末进位与 PG 的 interval 截断最多差 3 天，进程时区不同也落在这个范围内）。对不上的一律不恢复。
--   审计里的到期只到秒，按天向上取整的剩余天数在跨秒那一刻会差一天，所以要恢复秒以下（C2f 审查应改 1）：Go 的 AddDate 推一期
--   保留起点的秒以下，所以一条「链」（链头是新买或后台改到期，后面接着的续费）上各个到期的秒以下都与链头相同。链头是新买的，
--   取订单履约时刻的秒以下；链一直接到授权现在的到期（截到秒对得上）的，取授权到期的秒以下；两样都取不到的（链头是后台改的到期、
--   之后又改过），补上界 999999 微秒，宁可晚、偏向用户：时刻上晚不到 1 秒，但剩余天数按天向上取整，删除时刻离段末正好是整数天、
--   落在真实终点与补上的终点之间那不到 1 秒的边界附近时（离段末 1 天、2 天……都可能，不只最后一天），剩余天数会多算 1 天，
--   单段多退一天的钱，仍以这一单的实付封顶（C2f 第三轮审查建议 5）。后台改到期（node.grant_update）哪怕只改了备注也开一条新链，链头就不是新买的了，
--   后面续费的秒以下改从授权到期取或补上界（已知行为，规则见 module-order.md）。
-- 恢复不了的单（审计缺失、对不上、更早的周期快照）没有行：只有这几张单按原来的重排估，逐单不超过它自己的实付；记了段的单照段算（规则见 module-order.md）。
--
-- 锁与耗时（整个迁移在一个事务里，锁持到提交）：建一张新表与一个索引；外键 REFERENCES orders 在建表时给 orders 加 SHARE ROW EXCLUSIVE 锁、
--   一直持到回填结束提交（挡住这段时间里订单的写：建单、改状态都等它，读不受影响）；回填只读 audit_events（按 action 前缀索引取四种动作）、
--   orders、order_items、node_grants、node_products；链头的秒以下用三个 LEFT JOIN 取（不用相关子查询），耗时随审计条数线性增长。
--   实测（orb 里 PG 18，1.6 万条后台送的授权各续费一次，3.2 万条审计、1.6 万张单）：0.4 秒（4000、8000 条 0.10、0.19 秒），结果与改之前逐行相同；改之前的相关子查询 4000 条 18.5 秒、
--   8000 条 84 秒、1.6 万条 441 秒，超过下面的 statement_timeout 整笔回滚（C2f 第二轮审查应改 3）。线上独立节点是 V-84 新功能，几十到几百条。
--   预检：SELECT count(*) FROM audit_events WHERE action IN ('node.grant_purchase', 'node.grant_renew');
--   失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库保持原样，退款仍按旧算法；换低峰重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

CREATE TABLE order_node_periods (
  order_id   uuid PRIMARY KEY REFERENCES orders(id) ON DELETE RESTRICT,
  grant_id   uuid NOT NULL,
  starts_at  timestamptz NOT NULL,
  ends_at    timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT order_node_periods_span CHECK (ends_at > starts_at)
);

-- 删节点退款按授权取它的付费段（repo.NodePeriodsOfGrants）
CREATE INDEX order_node_periods_grant_idx ON order_node_periods (grant_id, starts_at);

-- 回填开始
WITH ev AS (
  SELECT a.id, a.action,
         COALESCE(a.data->>'grant_id', a.data->'after'->>'grant_id')::uuid AS grant_id,
         a.data->>'order_no' AS order_no,
         (CASE WHEN a.action = 'node.grant_update' THEN a.data->'after'->>'expires_at' ELSE a.data->>'expires_at' END)::timestamptz AS exp_sec
    FROM audit_events a
   WHERE a.action IN ('node.grant_create', 'node.grant_update', 'node.grant_purchase', 'node.grant_renew')
), seq AS (
  SELECT ev.*,
         lag(exp_sec) OVER w AS prev_sec,
         -- 链：每个不是续费的事件开一条，续费接在链上；续费的终点 = 前一个到期 + 一期，秒以下与链头相同
         sum(CASE WHEN action = 'node.grant_renew' THEN 0 ELSE 1 END) OVER w AS chain,
         row_number() OVER (PARTITION BY grant_id ORDER BY id DESC) AS from_last,
         count(*) OVER (PARTITION BY order_no) AS same_order
    FROM ev
   WHERE grant_id IS NOT NULL
  WINDOW w AS (PARTITION BY grant_id ORDER BY id)
), heads AS (
  SELECT DISTINCT ON (grant_id, chain) grant_id, chain, action AS head_action, order_no AS head_order
    FROM seq
   ORDER BY grant_id, chain, id
), chain_frac AS (
  -- 链头的秒以下：链头是新买的，取履约时刻的（终点 = 履约时刻推一期）；链一直接到授权现在的到期、截到秒对得上的，取授权到期的；
  -- 都取不到（链头是后台改的到期、后面又改过）为 NULL，下面按偏向用户的上界补。
  -- 三个 LEFT JOIN 各至多对上一行（order_no 唯一、每条授权只有一个 from_last = 1、node_grants 按主键），不用相关子查询：
  -- 那样每个链头都要重扫一遍 seq，耗时随审计条数平方增长（C2f 第二轮审查应改 3）
  SELECT h.grant_id, h.chain,
         COALESCE(o.fulfilled_at - date_trunc('second', o.fulfilled_at),
                  g.expires_at - date_trunc('second', g.expires_at)) AS frac
    FROM heads h
    -- head_action 这个条件去掉也一样（等价变异）：审计里只有新买与续费带 order_no，续费不当链头，别的链头 head_order 为 NULL、
    -- 本来就连不上订单；留着只是把「只有新买的链头取履约时刻」写明（C2f 第三轮审查建议 7）
    LEFT JOIN orders o ON h.head_action = 'node.grant_purchase' AND o.order_no = h.head_order
    LEFT JOIN seq l ON l.grant_id = h.grant_id AND l.chain = h.chain AND l.from_last = 1
    LEFT JOIN node_grants g ON g.id = l.grant_id AND date_trunc('second', g.expires_at) = l.exp_sec
), cand AS (
  SELECT o.id AS order_id, s.grant_id,
         CASE s.action WHEN 'node.grant_purchase' THEN o.fulfilled_at
                       ELSE s.prev_sec + COALESCE(f.frac, interval '999999 microseconds') END AS starts_at,
         s.exp_sec + COALESCE(f.frac, interval '999999 microseconds') AS ends_at,
         CASE i.snapshot_interval
           WHEN 'day' THEN make_interval(days => i.snapshot_interval_count)
           WHEN 'week' THEN make_interval(days => 7 * i.snapshot_interval_count)
           WHEN 'month' THEN make_interval(months => i.snapshot_interval_count)
           WHEN 'quarter' THEN make_interval(months => 3 * i.snapshot_interval_count)
           WHEN 'year' THEN make_interval(years => i.snapshot_interval_count)
         END AS span
    FROM seq s
    JOIN chain_frac f ON f.grant_id = s.grant_id AND f.chain = s.chain
    JOIN orders o ON o.order_no = s.order_no AND o.kind = 'node' AND o.status = 'fulfilled' AND o.fulfilled_at IS NOT NULL
    JOIN order_items i ON i.order_id = o.id
    JOIN node_products np ON np.id = i.node_product_id
    JOIN node_grants g ON g.id = s.grant_id AND g.user_id = o.user_id AND g.node_id = np.node_id
   WHERE s.action IN ('node.grant_purchase', 'node.grant_renew') AND s.same_order = 1 AND s.exp_sec IS NOT NULL
)
INSERT INTO order_node_periods (order_id, grant_id, starts_at, ends_at)
SELECT order_id, grant_id, starts_at, ends_at
  FROM cand
 WHERE starts_at IS NOT NULL AND span IS NOT NULL AND ends_at > starts_at
   AND ends_at BETWEEN starts_at + span - interval '4 days' AND starts_at + span + interval '4 days';
-- 回填结束

-- 只插不改：退款的依据，与订单行一样是留档
CREATE TRIGGER order_node_periods_append_only
  BEFORE UPDATE OR DELETE OR TRUNCATE ON order_node_periods
  FOR EACH STATEMENT EXECUTE FUNCTION deny_mutation();

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

-- 退回后退款回到按购买单重排的旧算法；表里的段丢掉，再 Up 时从审计重新回填（之后新履约的单审计照写，能恢复）。
DROP TABLE order_node_periods;
