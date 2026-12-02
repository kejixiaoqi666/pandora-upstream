-- +goose Up
-- 删除从没用过的套餐（00175）：purge_plan(套餐) 物理删掉套餐行及其版本、价格、额度、权益、权限组、可见组、加油包档位。
--
-- 版本、价格、额度、权益是只追加表（deny_mutation），运行角色删不了；做法同 00118 的 purge_user_data：
-- SECURITY DEFINER 以迁移角色执行，session_replication_role = replica 只在函数执行期间让禁删触发器不触发。
-- replica 期间外键触发器也不跑，所以删之前由函数自己按 pg_constraint 逐条核对：除了上面这些子表，
-- 任何表（订阅、订单明细、礼品卡、试用、独立节点、优惠券……以及以后新加的）只要还指着这个套餐、它的版本或价格，就拒绝（PL001）。
-- 注册试用设置（settings.signup.trial_plan_id）不挂外键，单独核对（PL002）。
-- 先对套餐行 FOR UPDATE：别的事务插入引用它的行要对它加 KEY SHARE，会被挡住，提交后外键检查失败；反过来先插的会让本函数等它提交后看到引用而拒绝。
--
-- 锁与耗时：只建函数，瞬间完成；不碰存量行。函数运行时只删一个套餐的几十行。
-- 预检：无。失败回滚：整笔回滚，库保持 00174 状态。
-- 部署后要重跑 panel/deploy/configure-app-role.sql（给运行角色授这个函数的 EXECUTE）。
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin
CREATE FUNCTION purge_plan(p_plan uuid) RETURNS void
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET session_replication_role = replica
SET statement_timeout = '30s'
AS $$
DECLARE
  v_versions uuid[];
  v_prices   uuid[];
  v_fk       record;
  v_hit      boolean;
BEGIN
  IF p_plan IS NULL THEN
    RAISE EXCEPTION '套餐 id 不能为空' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  PERFORM 1 FROM plans WHERE id = p_plan FOR UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION '套餐不存在' USING ERRCODE = 'no_data_found';
  END IF;
  IF EXISTS (SELECT 1 FROM settings WHERE key = 'signup.trial_plan_id' AND value #>> '{}' = p_plan::text) THEN
    RAISE EXCEPTION '套餐是注册试用套餐，不能删除' USING ERRCODE = 'PL002';
  END IF;

  SELECT coalesce(array_agg(id), '{}') INTO v_versions FROM plan_versions WHERE plan_id = p_plan;
  SELECT coalesce(array_agg(id), '{}') INTO v_prices FROM prices WHERE plan_id = p_plan;

  -- 子表以外、指向套餐 / 版本 / 价格的每条外键：按被引用列是 id（本套餐的那些行）或 plan_id（本套餐）核对
  FOR v_fk IN
    SELECT c.conrelid::regclass AS tbl, c.confrelid::regclass AS ref, a.attname AS col, fa.attname AS refcol
      FROM pg_constraint c
      CROSS JOIN LATERAL unnest(c.conkey, c.confkey) AS k(src, dst)
      JOIN pg_attribute a  ON a.attrelid = c.conrelid AND a.attnum = k.src
      JOIN pg_attribute fa ON fa.attrelid = c.confrelid AND fa.attnum = k.dst
     WHERE c.contype = 'f'
       AND c.confrelid IN ('plans'::regclass, 'plan_versions'::regclass, 'prices'::regclass)
       AND c.conrelid NOT IN ('plans'::regclass, 'plan_versions'::regclass, 'prices'::regclass,
                              'quota_definitions'::regclass, 'entitlements'::regclass, 'plan_node_pools'::regclass,
                              'plan_visible_groups'::regclass, 'plan_boosts'::regclass)
       AND fa.attname IN ('id', 'plan_id')
  LOOP
    IF v_fk.refcol = 'plan_id' THEN
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = $1)', v_fk.tbl, v_fk.col) INTO v_hit USING p_plan;
    ELSIF v_fk.ref = 'plans'::regclass THEN
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = $1)', v_fk.tbl, v_fk.col) INTO v_hit USING p_plan;
    ELSIF v_fk.ref = 'plan_versions'::regclass THEN
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = ANY ($1))', v_fk.tbl, v_fk.col) INTO v_hit USING v_versions;
    ELSE
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = ANY ($1))', v_fk.tbl, v_fk.col) INTO v_hit USING v_prices;
    END IF;
    IF v_hit THEN
      RAISE EXCEPTION '套餐已被 % 引用，不能删除', v_fk.tbl USING ERRCODE = 'PL001';
    END IF;
  END LOOP;

  DELETE FROM quota_definitions   WHERE plan_version_id = ANY (v_versions);
  DELETE FROM entitlements        WHERE plan_version_id = ANY (v_versions);
  DELETE FROM plan_node_pools     WHERE plan_id = p_plan;
  DELETE FROM plan_visible_groups WHERE plan_id = p_plan;
  DELETE FROM plan_boosts         WHERE plan_id = p_plan;
  DELETE FROM prices              WHERE plan_id = p_plan;
  DELETE FROM plans               WHERE id = p_plan;
  DELETE FROM plan_versions       WHERE plan_id = p_plan;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION purge_plan(uuid) FROM PUBLIC;

-- +goose Down
SET LOCAL lock_timeout = '5s';
-- 已删的套餐不能恢复（行已物理删除，审计 plan.delete 里留有名称与代码）；这里只撤函数。
DROP FUNCTION purge_plan(uuid);
