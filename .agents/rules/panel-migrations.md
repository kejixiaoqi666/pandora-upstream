---
globs:
  - "panel/db/migrations/**"
  - "panel/deploy/configure-app-role.sql"
  - "panel/deploy/bootstrap.sh"
  - "panel/internal/app/migrate.go"
---

# 迁移与运行角色

## goose 迁移

- 迁移在 `panel/db/migrations/*.sql`，`//go:embed *.sql` 嵌进二进制（`panel/db/migrations/migrations.go`），由 `pandora migrate up|down|status` 执行（`panel/internal/app/migrate.go`）。不用 GORM AutoMigrate。
- 迁移清单与账表：`pandora migrate manifest`（`migrations.Manifest`）打印每个迁移「版本 文件名 sha256」，构建时写进发布包 `deploy/MIGRATE-MANIFEST`。`pandora migrate up / down` 每次执行都把执行的迁移的 sha256 记进账表、执行前先对账（`db/migrations/ledger.go`，RUNBOOK 第 23 章），所以**已发布的迁移只能新增更高的号，不能改（一个字节都不行，含注释）、不能删、不能改名、不能补比已发布最高号低的号**：改了就和库里的账对不上，之后的升级被拒，确认变量也放不过。要改行为另写新迁移；还没发布的（在 `dev` 上、没进带清单的 `v*` 标签）照常可以改。
  - 守卫：`panel-deploy.yml` 的 `released-migrations-frozen` 先跑契约用例 `.github/scripts/migrations-frozen_test.sh`（基准标签不是祖先、标签打在自己身上、浅克隆），再跑 `.github/scripts/migrations-frozen.sh`，与带迁移清单（标签里的 `build-release.sh` 生成 `MIGRATE-MANIFEST`）的最近一个 `v*` 标签按 blob 逐个比（不要求标签是祖先：main 上 `--no-ff` 合并后打的标签从 dev 看不是；打在被检查的提交自己身上的标签不算）；还没有这样的标签时打印「还没有带清单的发布，跳过」并通过；浅克隆直接判红。红了就撤回那次改动，不改守卫。
- 唯一的例外：账表 `pandora_migrations.ledger` 不走 goose 迁移，也不是 AutoMigrate。它和 `goose_db_version` 一样是迁移执行器自己的元数据，由 `ledger.go` 的 `ensureLedger` 在 `pandora migrate up / down` 持 goose 会话锁时、同一个事务里幂等地建 schema 与表、收回 PUBLIC 与 `pandora_app` 的权限；schema 与表的属主必须是跑迁移的角色，`check`（`verify` 与 up / down 都过）核；`verify` 与运行角色从不建它。以后改它的结构同样在 `ensureLedger` 里幂等地做（`IF NOT EXISTS` 一类），不写进 goose 迁移（退迁移会把账连表删掉）。别的表照旧只能走 goose 迁移。
  - 放专用 schema 是为了权限：运行角色没有它的 USAGE，`configure-app-role.sql`（含回滚时换回的旧版）只给 `public` 下的表授权，碰不到它，所以那份文件里不提它。守卫：`db-roles_pg18_test.sh` 在 grants 之后、再补一次 public 全表授权之后都核运行角色读不到。
  - 它随核心备份走（`backup-postgres.sh` 整库导出）；`backup_tables_test.go` 钉住 public 之外只有这一张表。
- 迁移号：空出来的号不预占、不补；同时在做的几条线谁先合进 `dev` 谁按当时 `dev` 的最大号接续，后合的顺延（迁移测试不许有空号）。
- 迁移连接只读 `PANDORA_DATABASE_MIGRATION_URL`（属主角色 `pandora_owner`）；`serve` / `worker` 用运行角色 `pandora_app`，不读迁移 DSN。
- 编号严格递增；几路并行时合并按号从小到大。goose 的 Provider 缺省不接受「库里已到更高版本、又冒出一个没跑过的低号」。
- 别处生产库已执行过的迁移原样收编，文件逐字节不改（连注释、空白），登记在 `versions_test.go` 的 `frozenFiles`（sha256），由 `TestFrozenFilesUnchanged` 钉住；`frozenFiles` 只核对表里列出的文件，所以另有全部迁移的清单金样 `panel/db/migrations/testdata/manifest.golden`（`pandora migrate manifest` 的输出），`TestManifestMatchesGolden` 逐条比，删掉冻结表的条目再改文件也会红。新增、删除、改名、改号、改还没发布的迁移，都在 `panel/` 下 `go run ./cmd/pandora migrate manifest > db/migrations/testdata/manifest.golden` 重新生成，金样的改动随 diff 一起审；冻结文件那几行永远不该变。仓库检查要的补充（授权、属主登记、规则）放在别的迁移或规则文件里。现有：`00178_route_audit.sql`（分流规则审计；表归属见 `module-access.md`、`module-node-routing.md`）、`00179_plan_max_conns.sql`（套餐版本连接数上限 `plan_versions.max_conns`，见 `module-catalog.md`）、`00180_chain_group_route.sql` 与 `00181_chain_member_route_group.sql`（链式组路由组，最终是 `chain_groups.route_enabled`、`chain_members.route_group_id` 两列；属 node，见 `module-node-traffic.md`）、`00182_chain_member_route_rules_off.sql`（链式组落地关掉的路由组规则 `chain_members.route_rules_off`，属 node）、`00183_node_grant_traffic.sql`（独立节点单独计流量：`node_products.traffic_bytes` 归 catalog，`node_grants` 的流量四列归 subscription）。
- 收编时，我们自己占了同号、还没发布的迁移整体顺延到当时 `dev` 最大号之后（先后不变），只改被挪的文件。三次改号（号都是当时的号）：旧 dev 00178（去掉主题的 skin）→ 00199；旧 00179 `purge_fill_gaps`、00200 `purge_route_audit` → 00200、00201（12-01）；旧 00180 `security_defaults_off`、00181 `settings_release_billing_switches` → 00207、00208（12-01）；旧 00182–00209 → 00184–00211（12-02）。
- 读依赖（只在 Xboard 迁入的库上出现）：fill_gaps（00200）在 00184 之后跑，从低于 00179 的版本升上来、`user_legacy_passwords` 里只剩已彻底删除用户的行、`legacy_orders` 与 `commission_openings` 为空的库，`release.subscription.legacy_link` 会种成「开」，管理员可在后台「安全 → 开关」里关掉。
- 跑过旧号的开发库：orb 里 `.agents/setup` 会自动重建开发库（迁移或种子失败时删卷重建一次，连同维护库 `pandora_test`），不用照这里修；下面给本机用户。拿不准是哪种、修完 `migrate status` 仍有未执行的、或停在 12-01 第二次改号之前更早状态的，直接重建开发库；维护库（`make test-pg` 的 `pandora_test`）删掉让它重建，没有账的维护库同样删掉重建。
  - **先修再确认**：每次 `migrate up` 前按 `migrate verify` 最后一行 `needs-confirmation` 后面的数设 `PANDORA_MIGRATIONS_VERIFIED`；确认变量只是让程序相信库里的迁移与这一版是同一批，没修就确认，账上会记成新文件、库里却还是旧内容（例如停在 00209 没修就设 209 跑 `up`，会在 00210 报 `duplicate key value violates unique constraint "feature_switches_code_unique" (SQLSTATE 23505)`，`verify` 却变成 `ok`、库里没有 `node_grants.traffic_limit` 等列）。
  - 修法都是在一个事务里补被收编迁移的 Up，再从被挪的第一个号起整段删了重登 goose 行；不能只改那几行的号：goose 退迁移按行的执行先后，不按版本号。脚本第二行先查库里已执行的最高号，不对就报错，整个事务什么都不改。修完 `migrate verify` 报 `needs-confirmation <新最高号>`（重登的行没有账），设它跑 `migrate up`（什么都不执行，补记账），`verify` 变 `ok`。
  - 停在 00209（12-02 改号前，最常见；有账时 `verify` 报 `mismatch`，没账时报 `needs-confirmation 209`）：执行下面这段，之后设 `PANDORA_MIGRATIONS_VERIFIED=211`。没到 00209 的先用改号前的程序 `migrate up` 到 209 再修；还没到 00182 的不用修。
    ```
    { echo 'BEGIN;'
      echo 'DO $c$ DECLARE v bigint; BEGIN SELECT max(version_id) INTO v FROM goose_db_version WHERE is_applied; IF v IS DISTINCT FROM 209 THEN RAISE EXCEPTION $m$库里已执行的最高号是 %，不是 209$m$, v; END IF; END $c$;'
      awk '/^-- \+goose Down/{exit} 1' panel/db/migrations/00182_chain_member_route_rules_off.sql
      awk '/^-- \+goose Down/{exit} 1' panel/db/migrations/00183_node_grant_traffic.sql
      echo 'DELETE FROM goose_db_version WHERE version_id >= 182;'
      echo 'INSERT INTO goose_db_version (version_id, is_applied) SELECT v, true FROM generate_series(182, 211) AS v;'
      echo 'COMMIT;'; } | psql -v ON_ERROR_STOP=1 <以属主或超级用户连开发库>
    ```
  - 停在 00206（12-01 第二次改号前）：执行下面这段，之后设 `PANDORA_MIGRATIONS_VERIFIED=208`；已种的六个开关与防御设置保持库里原来的值，不重新判定。没到 00206 的先用改号前的程序迁到 206 再修（不能直接修，重登会把没跑过的号记成已执行）；还没到 00180 的不用修。修完再用 12-02 改号前的程序迁到 00209，按上一条修。
    ```
    { echo 'BEGIN;'
      echo 'DO $c$ DECLARE v bigint; BEGIN SELECT max(version_id) INTO v FROM goose_db_version WHERE is_applied; IF v IS DISTINCT FROM 206 THEN RAISE EXCEPTION $m$库里已执行的最高号是 %，不是 206$m$, v; END IF; END $c$;'
      awk '/^-- \+goose Down/{exit} 1' panel/db/migrations/00180_chain_group_route.sql
      awk '/^-- \+goose Down/{exit} 1' panel/db/migrations/00181_chain_member_route_group.sql
      echo 'DELETE FROM goose_db_version WHERE version_id >= 180;'
      echo 'INSERT INTO goose_db_version (version_id, is_applied) SELECT v, true FROM generate_series(180, 208) AS v;'
      echo 'COMMIT;'; } | psql -v ON_ERROR_STOP=1 <以属主或超级用户连开发库>
    ```
- 每个迁移都要有 `-- +goose Down`，能逆就写真正的逆操作；确实不可逆的在 Down 里写明原因（照 `00001_base.sql` 留 citext 的写法）。
- 往返两处验证：
  - `panel/db/migrations/migrations_test.go` 的 `TestRoundTrip`：Up → `downAll`（测试文件里的辅助函数）→ Up，并断言全部版本 Applied（要 `PANDORA_TEST_DATABASE_URL`）。
  - CI `panel-newstack.yml` 的 Migration round trip 步骤：用编好的二进制跑 `migrate up` → `status` → `down` → `up`。
- 函数体、DO 块用 `-- +goose StatementBegin` / `StatementEnd` 包住，否则 goose 按分号切错。
- 回滚兼容检查对着的那一版程序要跑得了迁移后的库（那一版是预测基准，`release.sh predicted-base` 给出，一般是上一个已发布的 Release；回滚只换程序、不退迁移，RUNBOOK 第 10 章「只换程序的回滚」）：删列、改名分两步，新列可空或带缺省值，不收紧旧程序会写的约束。守卫：`rollback-compat.yml`（`.github/scripts/rollback-compat.sh`），红了拆两步，拆不了经用户确认登记 `panel/db/ROLLBACK-BREAKING`（写法见 new-migration skill 检查表）。
- 迁移一律**扩展再收缩**（用户 2026-12-12 定）：先加新的、保留旧的，旧程序照常能跑（新列可空或有缺省值，不删、不改名、不收紧约束）；下一版把代码切到新的；回滚目标不再依赖旧的之后，再一版才删。发版时 `release.yml` 拿预测基准的程序跑这一版迁移后的库，不过就不出包（RUNBOOK 第 10 章「只换程序的回滚」）；`ROLLBACK-BREAKING` 登记也算不过。新版就绪后自动回滚绝不退迁移，所以「能退 Down」不能代替这一条。

## 锁与 DDL 预案（会锁大表、失败代价高的 DDL 写清预检、超时与回滚）

- 改已有表的迁移开头写 `SET LOCAL lock_timeout = '5s'`（拿不到锁就失败重来，不排在业务事务后面堵整张表），耗时可能长的再加 `SET LOCAL statement_timeout`。
- 文件头写三段：锁与耗时（拿什么锁、挡住什么、和哪张表的行数成正比）、预检（上线前查什么行数）、失败回滚（失败后库是什么状态、怎么重试）。范本：`00016_commission_review.sql`、`00024_node_alive_by_subscription.sql`。
- goose 缺省把每个迁移放在一个事务里，事务内不能 `CREATE INDEX CONCURRENTLY`。表到百万行级时拆成带 `-- +goose NO TRANSACTION` 的迁移（加约束用 `NOT VALID` 再 `VALIDATE`）；这种文件里 `SET LOCAL` 不生效，改用会话级 `SET`。合入前要在 `panel/db/NOTX-VERIFIED` 登记专项验证（守卫 `.github/scripts/migrations-notx.sh`，做法见 new-migration skill「坑」），没登记的版本发版时也判「迁移升级：不上线」。现有迁移都还没用到。

## 只追加表与禁删表

- 证据类表（账本、审计、流水）挂 `deny_mutation()`（BEFORE UPDATE OR DELETE OR TRUNCATE，FOR EACH STATEMENT）；允许改状态、不许删的表挂 `deny_delete()`。两个函数在 `00001_base.sql`，用例 `TestDenyMutation`。
- 语句级触发器对空表也拒：Down 里不要对这类表 DELETE，直接 DROP 表或保留行。
- 保留期清理走 `SECURITY DEFINER` 函数，定义上带 `SET search_path = pg_catalog, public, pg_temp` 与 `SET session_replication_role = replica`，分批、每批有上限，并 `REVOKE ALL … FROM PUBLIC`（照 `00023_node_retention.sql` 的 `purge_node_metrics`）。新加一个这类函数，要同时在 `panel/deploy/configure-app-role.sql` 的白名单里登记，否则 grants 失败；上一版的收权脚本不认它，回滚兼容检查会红，这一版只能登记回滚要退库（`panel/db/ROLLBACK-BREAKING`）。

## 运行角色收敛（configure-app-role.sql）

- 安装顺序：`bootstrap.sh roles` 建库与两个角色 → `pandora migrate up` → `bootstrap.sh grants` 以 postgres 超级用户跑 `panel/deploy/configure-app-role.sql`（`panel/deploy/install-lib.sh` 的 `pandora_bootstrap_db` / `pandora_migrate`）。每次迁移后都要重跑 grants。
- 这份 SQL 是幂等的收敛脚本，不是迁移。它做的事：
  - 按库给 `pandora_app` 钉住 `search_path`、`jit = off`、`statement_timeout = '15s'`（`ALTER ROLE … IN DATABASE`，不用集群级设置）；
  - `pandora_app` 不许是任何表、函数、schema、类型的属主，否则 RAISE；
  - 收回 `goose_db_version` 的全部权限；
  - 按 `deny_mutation` / `deny_delete` 触发器自动收回对应表的 UPDATE / DELETE；
  - SECURITY DEFINER 函数按白名单授 EXECUTE，发现没登记的直接失败。
- 新表靠这份脚本自动收权，迁移里不要写针对 `pandora_app` 的 GRANT / REVOKE。
- 迁移由属主角色跑，不受 15 秒限制；但迁移里建的、由运行角色调用的函数受这个限制，要分批。
- `jit = off` 在 `panel/deploy/postgresql-pandora.conf` 与开发数据基座 `panel/dev/docker-compose.yml` 也各关一次，是有意的双保险，不要在会话里再打开。

- 迁移写法另见 `docs/style/go.md` 第 8 节。
