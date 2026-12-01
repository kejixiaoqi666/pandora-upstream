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
- 别处生产库已执行过的迁移原样收编，文件逐字节不改（连注释、空白），登记在 `versions_test.go` 的 `frozenFiles`（sha256），由 `TestFrozenFilesUnchanged` 钉住；仓库检查要的补充（授权、属主登记、规则）放在别的迁移或规则文件里。现有：`00178_route_audit.sql`（朋友生产库已应用的分流规则审计；表归属见 `module-access.md`、`module-node.md`）、`00179_plan_max_conns.sql`（朋友生产库已应用的套餐版本连接数上限 `plan_versions.max_conns`；功能代码待收编，见 `module-catalog.md`）。原来的 dev 00178（去掉主题的 skin）因此改号为 00199。跑过旧 dev 00178 的开发库（goose 只按号记，把它当成已执行的 route_audit），升级时在 00199 报 `constraint "site_themes_skin_check" of relation "site_themes" does not exist (SQLSTATE 42704)`。修法任选其一：重建开发库；或者按顺序：① `migrate up` 一次，会报上面那条错，00199 没跑成，库停在 00198（`migrate status` 里 198 已执行、199 未执行）；② 在一个事务里执行 `00178_route_audit.sql` 的 Up 正文（只取 Up，别连 Down 一起执行把表又删了：`awk '/^-- \+goose Down/{exit} 1' panel/db/migrations/00178_route_audit.sql`），再 `INSERT INTO goose_db_version (version_id, is_applied) VALUES (199, true)`；③ 再 `migrate up`。效果等价，12-01 在 orb 里实测。M3 之后 ③ 会在 00200 失败（这种库的 fill_gaps 已以旧号 00179 执行过）：库停在 00198 的（M2 合入之前的 dev），做完 ①② 不做 ③，接着看下一条 M3 的情况 C。P4b（迁移账表，RUNBOOK 第 23 章）合入后，这条修法每次 `migrate up` 之前都要先确认（12-01 在 orb 里用旧 dev 程序迁到 198 的库实测）：旧 dev 程序迁的行都没有账，① 的 `migrate up` 先对账、什么都不执行，报 `needs-confirmation <V>`，设 `PANDORA_MIGRATIONS_VERIFIED=<V>` 再跑 ①（V 取库里已执行的最高号，就是 `migrate verify` 最后一行 `needs-confirmation` 后面的数，迁到 198 的库是 198）；放行时 178 补记成 `00178_route_audit.sql`，库里却还是去掉 skin 的那一份，所以 ① 之后紧接着做 ②，别停在这里。② 手工 INSERT 的 199 那一行在账表里没有记录，③ 之前 `migrate verify` 报 `needs-confirmation 199`，设 `PANDORA_MIGRATIONS_VERIFIED=199` 再 `migrate up`（设 198 照样拒绝），之后 `migrate verify` 是 `ok`。账表里已经记过旧 dev 00178（`file` 是去掉 skin 的那个名字，跑过 P4b 分支程序的开发库）的，`verify` 报 `mismatch`，确认变量放不过，只能重建开发库。顺序弄反、库还没到 00198 就先登记了 199 的，goose 报 `detected N missing (out-of-order) migration(s) lower than database version (199): version …`（12-01 实测）：删掉 `goose_db_version` 里 `version_id = 199` 那一行，从 ① 重来。
- 12-01（M3）朋友生产库又执行了 00179，我们原来的 `00179_purge_fill_gaps` 改号为 00200、`00200_purge_route_audit` 改号为 00201（先后不变）。goose 只按号记，跑过旧号的开发库升级时按库里的最高号分三种情况（12-01 在 orb 里用合了 P4b、M3 的 dev 程序三种都造过实测，修完 `migrate verify` 都是 `ok`、表结构与新建库相同）。P4b 之后每次 `migrate up` 前都要按 `migrate verify` 最后一行 `needs-confirmation` 后面的数设 `PANDORA_MIGRATIONS_VERIFIED`；**先修再确认**：确认变量只是让程序相信库里的迁移与这一版是同一批，没修就确认，账上会记成新文件，库里却还是旧内容。
  - A 库里已有 00200（M2 合入之后的 dev）：`migrate up` 不报 SQL 错，但 00179 被当成已执行，`plan_versions.max_conns` 没有建，之后 `migrate down` 退到 00179 时报 `column "max_conns" of relation "plan_versions" does not exist (SQLSTATE 42703)`。修：在一个事务里执行 00179 的 Up 正文（`awk '/^-- \+goose Down/{exit} 1' panel/db/migrations/00179_plan_max_conns.sql`），再设 `PANDORA_MIGRATIONS_VERIFIED=200` 跑 `migrate up`，走到 00201。
  - B 库里最高到 00199（M2 已合、还没有 00200 的中间状态）：`migrate up` 在 00200 报 `function access_relay_backfill(date, integer, cidr[]) does not exist (SQLSTATE 42883)`（fill_gaps 已经以旧号 00179 执行过）；P4b 之后先报 `needs-confirmation 199`，设 199 放行后再在 00200 报这条。修：在一个事务里执行同一段 00179 Up 正文并 `INSERT INTO goose_db_version (version_id, is_applied) VALUES (200, true)`，这时 `migrate verify` 报 `needs-confirmation 200`，设 `PANDORA_MIGRATIONS_VERIFIED=200` 再 `migrate up`（设 199 被拒：「不等于库里已执行的最高版本 200」），走到 00201。
  - C 库里最高到 00198（M2 合入之前的 dev，00178 是旧的去 skin、00179 是旧的 fill_gaps）：`migrate up` 先在 00199 报上一条的 42704。修：先做上一条 M2 段的 ①（设 `PANDORA_MIGRATIONS_VERIFIED=198`，照样在 00199 报 42704）和 ②（补 00178 Up、登记 199），**不做 ③**；再做 B 的修法（补 00179 Up、登记 200），`migrate verify` 报 `needs-confirmation 200`，设 `PANDORA_MIGRATIONS_VERIFIED=200` 再 `migrate up`，走到 00201。
  - 账表里已经按旧号记过 179、200 的（跑过 P4b 分支程序的开发库，账上是 `00179_purge_fill_gaps.sql`、`00200_purge_route_audit.sql`），`verify` 报 `mismatch`，确认变量放不过，只能重建开发库。
  - 读依赖（无害，只在 Xboard 迁入的库上出现）：00184 按 `legacy_orders`、`user_legacy_passwords`、`commission_openings` 有没有行决定 `release.subscription.legacy_link` 的初始值，fill_gaps 的孤儿清理会删掉已彻底删除用户的 `user_legacy_passwords`。原来 fill_gaps（00179）在 00184 之前跑，挪到 00200 以后在它之后跑：从低于 00179 的版本升上来、`user_legacy_passwords` 里只剩已清除用户的行、另外两张表为空的库，这个开关会种成「开」（以前是「关」）。管理员可在后台「安全 → 开关」里关掉。
  - 拿不准是哪种、或修完 `migrate status` 仍有未执行的，直接重建开发库。测试用的维护库（`make test-pg` 的 `pandora_test`）同理，删掉让它重建即可；P4b 之前的程序迁过的维护库在 P4b 之后的测试里全部报「没有账」，也是删掉重建。
- 每个迁移都要有 `-- +goose Down`，能逆就写真正的逆操作；确实不可逆的在 Down 里写明原因（照 `00001_base.sql` 留 citext 的写法）。
- 往返两处验证：
  - `panel/db/migrations/migrations_test.go` 的 `TestRoundTrip`：Up → `downAll`（测试文件里的辅助函数）→ Up，并断言全部版本 Applied（要 `PANDORA_TEST_DATABASE_URL`）。
  - CI `panel-newstack.yml` 的 Migration round trip 步骤：用编好的二进制跑 `migrate up` → `status` → `down` → `up`。
- 函数体、DO 块用 `-- +goose StatementBegin` / `StatementEnd` 包住，否则 goose 按分号切错。

## 锁与 DDL 预案（会锁大表、失败代价高的 DDL 写清预检、超时与回滚）

- 改已有表的迁移开头写 `SET LOCAL lock_timeout = '5s'`（拿不到锁就失败重来，不排在业务事务后面堵整张表），耗时可能长的再加 `SET LOCAL statement_timeout`。
- 文件头写三段：锁与耗时（拿什么锁、挡住什么、和哪张表的行数成正比）、预检（上线前查什么行数）、失败回滚（失败后库是什么状态、怎么重试）。范本：`00016_commission_review.sql`、`00024_node_alive_by_subscription.sql`。
- goose 缺省把每个迁移放在一个事务里，事务内不能 `CREATE INDEX CONCURRENTLY`。表到百万行级时拆成带 `-- +goose NO TRANSACTION` 的迁移（加约束用 `NOT VALID` 再 `VALIDATE`）；这种文件里 `SET LOCAL` 不生效，改用会话级 `SET`。现有迁移都还没用到。

## 只追加表与禁删表

- 证据类表（账本、审计、流水）挂 `deny_mutation()`（BEFORE UPDATE OR DELETE OR TRUNCATE，FOR EACH STATEMENT）；允许改状态、不许删的表挂 `deny_delete()`。两个函数在 `00001_base.sql`，用例 `TestDenyMutation`。
- 语句级触发器对空表也拒：Down 里不要对这类表 DELETE，直接 DROP 表或保留行。
- 保留期清理走 `SECURITY DEFINER` 函数，定义上带 `SET search_path = pg_catalog, public, pg_temp` 与 `SET session_replication_role = replica`，分批、每批有上限，并 `REVOKE ALL … FROM PUBLIC`（照 `00023_node_retention.sql` 的 `purge_node_metrics`）。新加一个这类函数，要同时在 `panel/deploy/configure-app-role.sql` 的白名单里登记，否则 grants 失败。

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
