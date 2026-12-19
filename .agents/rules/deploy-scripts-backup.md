---
globs:
  - "panel/deploy/backup-*"
  - "panel/deploy/verify-backup.sh"
  - "panel/deploy/restore-postgres.sh"
  - "panel/deploy/webdav-backup-hardening_mock_test.sh"
  - "panel/deploy/install-lib.sh"
  - "panel/deploy/systemd/pandora-backup.*"
---

# 部署脚本与模板：加密备份

`deploy-scripts.md` 的子领域（所有部署脚本共用的约定与索引在那份）。

- 加密备份与防篡改验证：
  - 备份三件套（`backup-postgres.sh`、`verify-backup.sh`、`restore-postgres.sh`）采用 age 私钥（`/etc/pandora/backup-age.key`）加密，备份包含由 HMAC 签名的本地封条（`.seal` 文件，`pandora backup seal-local`）。
  - 备份分三种，都加密、校验、封条，没有明文 dump 落盘（合并待拍板第 11、12、14、53–55 项）：
    - 核心备份（`backup-postgres.sh`，顶层；`pandora-backup.timer` 每小时一次，xiaobai 2026-12-19 定）：`--compress=zstd`，`pandora backup telemetry-tables` 列的遥测表 `--exclude-table-data`；留存按归档名里的 UTC 时间：2 天内每份都留，再往前每个 UTC 日留最新一份、留到 `PANDORA_BACKUP_RETENTION_DAYS` 天（缺省 14），最新一份不删；只有 `.sha256` 与 `.seal` 都在的才占名额（断电留下的没封条的归档恢复不了，占了某天会把那天的完整备份挤掉），残件只按天数留；维护锁只在导出、封条、清理时拿（被占着等最多 30 分钟），传异地前放掉；只有定时这一次（不带参数）传异地（WebDAV 或 `PANDORA_BACKUP_REMOTE_HOOK`），结果 touch 备份目录的 `.offsite-ok` / `.offsite-failed`（面板只能列目录，据修改时间判断「配了异地却几天没传成」；没配异地两样都不写，不告警）。
    - 全量（`--full`，或后台「数据保留」的 `retention.backup_weekly_full` 开着时最新一份全量满 7 天（差半小时以内也算）由定时那次在传完异地后重新拿锁顺带做，脚本以超级用户读 settings 那一行，读不到当成关）：放 `full/`（root 0700），只在本地，留最新 2 份。
    - 升级换程序前（`upgrade.sh` 的 `pre_change_backup`，upgrade 与 install 两条路径，xiaobai 2026-12-19 定）：先等维护锁空出来（12-19 之前装的脚本上传期间一直拿着锁），再直接跑装着的 `backup-postgres.sh --local-only`（不经 `pandora-backup.service`：它可能正在传异地），只写本地核心备份、不传异地，失败就拒绝升级。
    - 安装器的升级前备份（`install-lib.sh` 的 `pandora_pre_upgrade_dump`，安装器 [4/8] 停服后）：整库，`runuser -u postgres` 出库 → age → 解开让 `pg_restore --list` 读一遍（读完剩余流防 SIGPIPE）→ `.sha256` → 发布包里新版本的 `pandora backup seal-local`；放 `pre-upgrade/`（root 0700），不传异地；新的一份核过之后才清旧的：留最新 2 份、超过 7 天的删，以前的明文 `pre-upgrade-*.dump` 一并删。同一秒里已有同名就等到下一秒，不覆盖。
    - 开始前估大小：同目录上一份归档的大小（`newest_archive` 用 `sort -z | tail`，不用 `sort -r | head`：pipefail 下 head 提前退出让 sort 收到 SIGPIPE，12-13 生产 82 份归档时升级前备份因此被拒；守卫 `backup-scripts_mock_test.sh`）（没有就按库大小的五分之一），备份目录空闲不到 1.5 倍就不开始，touch `.space-short`、以失败退出（失败 hook 照调），成功的核心备份删掉它；全量没空间 touch 备份目录顶层的 `.full-space-short`（不是 `.space-short`，状态页分开说），全量做成或每周全量开关关着时删掉；系统状态页据它告警「备份空间」，最新一份比上一份大三成且多 8 MB 以上告警「备份大小」。`healthcheck.sh` 另看备份目录所在分区的水位（与 / 同一分区时不重复报）。
    - 守卫：`backup-provenance_mock_test.sh`（root 真跑：排除表、`--full`、空间不足不开始、异地标记、按小时与按天留存、每周全量、上传期间 `--local-only` 不等、锁被占着时等）、`upgrade_mock_test.sh` 用例 4、4b、`install_mock_test.sh`（升级前备份加密、封条、留存、明文删除）、`healthcheck_mock_test.sh`。
  - 运维连库函数 `pandora_pg` 在备份三件套中内联独立实现，以 postgres 超级用户直连回环 `127.0.0.1:POSTGRES_PORT`，口令通过 `PGPASSWORD` 传入，不依赖 `runuser`（以兼容 systemd 的 `SystemCallFilter=~@privileged` 限制）。守卫：`backup-scripts_mock_test.sh`、`backup-provenance_mock_test.sh`、`webdav-backup-hardening_mock_test.sh`。
