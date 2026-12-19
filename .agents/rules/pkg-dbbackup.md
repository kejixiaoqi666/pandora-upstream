---
globs:
  - "panel/internal/pkg/dbbackup/**"
  - "panel/internal/app/backup.go"
---

# 数据库备份（dbbackup 与 pandora backup）

改备份分类（`TelemetryTables`）前先对照 `money-checklist.md` 第三类：防重复扣的去重记录必须和它保护的计费状态同在核心备份。

## 入口与配置

- CLI 在 `panel/internal/app/backup.go`：`pandora backup` 子命令（`dir`、`telemetry-tables`、`seal-local`、`verify-local-seal`、`webdav-upload`、`init-signing-key`、`verify-manifest`）。除 `dir`、`telemetry-tables` 外都要求 root（`dbbackup.RequireRootRuntime`）。
- `telemetry-tables` 打印 `dbbackup.TelemetryTables`（`tables.go`）：核心备份只带结构、不带数据的表，`backup-postgres.sh` 逐个给 `pg_dump --exclude-table-data`。备份命令用排除表而不是列核心表（漏列只是备份大一点）。守卫 `db/migrations/backup_tables_test.go`（PG）：public 下每张表恰好归在用例里的核心名单 `coreTables` 或这份清单其中一边（新加表没归类、两边都列、名单里的表不存在都红）；清单外的表没有外键指向清单里的表（否则只用核心备份恢复时外键建不上）。归类口径：能重新上报、重新算出、重新下载的遥测与统计进清单；业务数据和人工维护的配置与结论（如带管理员复核结论的 `guard_verdicts`、`guard_sub_verdicts`）进核心。和核心里的状态成对的去重记录也进核心：流量上报的留档 `node_traffic_reports` 只备结构，但防重复扣量的去重键 `node_traffic_report_keys` 在核心（扣掉的配额在核心里，键不在的话恢复后节点重发会再扣一次；守卫 `TestIngestTrafficReplayAfterCoreRestorePG`）。
- `webdav-upload` 总时限 `webdavUploadTimeout`（45 分钟）；失败只报阶段名，不带远端地址与凭据（`runWebDAVUpload`）。
- `pandora backup dir` 经 `config.LoadBackupDir` 只读 `backup.dir`（配置文件 / `PANDORA_BACKUP_DIR`，缺省 `config.DefaultBackupDir`），**不走**完整 `config.Load`（那会要求数据库、Redis 与密钥）。
- WebDAV 配置缺省路径 `dbbackup.DefaultWebDAVConfigPath`；`LoadWebDAVRuntimeConfig` 读 JSON 后校验签名密钥、检查点、Hook 均为绝对路径且互不相同（`config.go`）。

## 私密文件：openSecureRegular

- WebDAV 口令、清单签名种子、检查点、本地归档与 `.sha256` 等，一律经 `openSecureRegular` / `readPrivateFile`（`config.go`）；**不要**对同类输入另写 `os.Open`。
- 打开前 `validateSecureParent`：父目录属主 root、组与其他人不可写（可读，安装布局是 0750 root:pandora）、不经符号链接；打开后核对普通文件、属主、权限、单硬链接、打开期间路径未变（`openSecureRegular`）。
- **Linux**：`file_owner_linux.go`——可信属主 `secureFileOwnerUID`（生产为 root）；`file_open_linux.go` 用 `O_NOFOLLOW` 只读打开。
- **非 Linux**：`file_owner_other.go` / `file_open_other.go` 对属主/硬链接/父目录等为空实现；`RequireRootRuntime` 直接报「只支持 Linux」。**macOS 上测过不能代表 Linux 权限行为**；Linux 专测见 `file_owner_linux_test.go`（`secureTempDir`、改写 `secureFileOwnerUID`）。
- `secureFileOwnerUID`、`checkpointHookRoot` 仅为同包测试改写，不经配置、环境变量或导出接口暴露（`file_owner_linux.go`、`checkpoint_hook.go` 注释）。

## 检查点复制 Hook

- Hook 路径必须在固定根 `checkpointHookRoot`（生产 `/opt/pandora/checkpoint-sink`）；`validateCheckpointHookPath` / `ReplicateTrustedCheckpoint` 拒绝其它目录——**不可配置到任意路径**（能配路径等于能执行任意代码）（`checkpoint_hook.go`）。
- 执行前 `openSecureRegular` 读 Hook 与检查点；Hook 须可执行；回执须匹配 `AEPB-CHECKPOINT-RECEIPT-V1` + 检查点 SHA256（`ReplicateTrustedCheckpoint`）。

## 本地对与 WebDAV 上传

- `VerifyLocalPair`：归档与 `归档.sha256` 同目录、命名符合 `backupObjectName`；校验文件内容 SHA256 后再读归档（`config.go`）。
- `BeginManifestTransaction`：在检查点 `.lock` 上准备签名清单；`Commit` 原子写本地可信检查点；上传顺序见 `runWebDAVUpload`（探测 → 归档 → checksum → manifest → `Commit` → `ReplicateTrustedCheckpoint`）。
- `WebDAVClient`：对象名只接受 `pandora-postgres-*.dump.age` / `.sha256` / `.manifest.json` 后缀；发布用临时 `.partial.<uuid>` 再 `MOVE`，`Overwrite: F`；上传后按摘要回读校验（`webdav.go`）。
- 全量与升级前备份同名（`pandora-postgres-<时间>.dump.age`），放在备份目录的 `full/`、`pre-upgrade/` 子目录里，`VerifyLocalPair` 与封条照样认；只有顶层的核心备份上传异地。
- 远端留存（`remote_retention.go`）：`webdav-upload` 在检查点复制之后调 `PruneRemote`——PROPFIND Depth 1 列目录，`RemoteRetention`（纯函数）按「2 天内每份都留、再往前每个 UTC 日最新一份留到 14 天（xiaobai 2026-12-19 定）、再往前每 ISO 周最新一份留 8 周、每月最新一份留 12 个月」挑出要删的，最新一份不管多旧都留；只有三种对象齐全的才进 `RemoteRetention`、占名额，上传中途失败的残件（`partialDrops`）留 14 天后删，远端一份完整的都没有时不删；只认本工具的三种对象，别的文件不碰；一次最多删 `remoteDeleteMax`（200）份，先删最旧的，余下的下一次接着删。清理失败不算上传失败，结果行写 `prune=failed`（成功写 `pruned=N`）。

## 签名清单链

- `manifest.go`：`BuildSignedManifest` 链式 `sequence` 与 `previous_manifest_sha256`；同一 `backup_id` 制品冲突报错；`ParseAndVerifyManifest` / `VerifyRecoveryBundle` 用于恢复核验。
- `init-signing-key` 用 `O_EXCL` 创建种子文件，不覆盖已有（`InitializeManifestSigningKey`）。
