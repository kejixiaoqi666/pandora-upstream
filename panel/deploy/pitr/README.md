# PostgreSQL 18 物理恢复演练

**现有 WebDAV hook 只交付逻辑备份，不能证明 WAL 连续或异地可恢复。** 不把 WebDAV 挂载、同步目录、上传成功、最后段号或 `.offsite-ok` 当作证据。这里独立使用 pgBackRest，生产候选是单个异地 S3 仓；本地 POSIX 仓仅做实验。没有接入安装、升级、自动回滚或现有备份定时器。

## 每天全备，持续归档

以下是待审配置，未在异地实测。用支持 PG18 的 pgBackRest（实验版本 2.60.1）、PG18 工具、jq、openssl。源端以 postgres 系统用户运行，使用可信 PATH 和独立 0600 配置，不设 `PGBACKREST_*`。核对数据目录、端口和 socket；`mark` 通过 PGHOST、PGPORT 连同一主库。沿用现有认证，必要时用 0600 的 PGPASSFILE，不改访问策略。

```ini
[global]
repo1-type=s3
repo1-s3-endpoint=<异地端点>
repo1-s3-region=<区域>
repo1-s3-bucket=<独立桶>
repo1-s3-key=<访问标识>
repo1-s3-key-secret=<访问密钥>
repo1-path=/pandora-pg18
repo1-cipher-type=aes-256-cbc
repo1-cipher-pass=<独立随机口令>
repo1-retention-full=14
archive-async=n
archive-check=y
[pandora]
pg1-path=<数据目录>
pg1-port=<端口>
pg1-socket-path=<套接字目录>
```

保持 TLS 校验。口令另存异地，独立保管配置、PG 外置文件、扩展和恢复凭据。全备覆盖整个集群，含遥测与角色；14 指成功全备数。由 pgBackRest 一并管理 WAL 到期，不另设提前删除规则。另做不可变保留或独立副本，防源机凭据失陷删除备份。

经变更审批才配置 PG，`archive_mode` 需要重启。若已有归档命令先核对用途，不能覆盖另一条链。

```ini
wal_level = replica
archive_mode = on
archive_timeout = 60s
archive_command = '/usr/bin/pgbackrest --config=/etc/pgbackrest/pandora.conf --stanza=pandora archive-push "%p"'
```

首次用同一 `--config`、`--stanza` 执行 `pgbackrest stanza-create`、`pgbackrest check`，再执行首次 `pitr.sh full /etc/pgbackrest/pandora.conf`。每天低峰执行一次，例如 postgres 用户的 crontab：

```cron
15 2 * * * /opt/pitr/pitr.sh full /etc/pgbackrest/pandora.conf
```

监控任务退出码、上次成功全备时间、`pg_stat_archiver` 失败增量、待归档 `.ready` 数量和磁盘水位。归档阻塞会撑满 `pg_wal`，立即处理容量和传输故障，不能手删 WAL 或伪报成功。60 秒只是有写入时的切段目标，不保证上传延迟或零损失。

## 验证一个具体恢复点

1. 先停写并排空在途事务，保持写屏障。源端执行 `pitr.sh mark /etc/pgbackrest/pandora.conf`，保存本次输出的一行：全备标签、集群标识、时间线、恢复点 LSN、随机名。它会写 WAL 并切段，返回不代表归档完成。再运行同仓 `pgbackrest check`。任一步失败都不能使用旧输出。
2. 经独立可信通道传递本次标记。在与源机隔离的临时主机，只给异地仓只读权限，禁止访问源库、旧目录及缓存。用同架构、同 PG18 版本和匹配的区域设置，准备足够放下全库的加密临时盘。只接受可信备份，不能把启动物理副本当成沙箱。用独立非 root 账号设置 `TMPDIR`，运行 `PGDATABASE=<目标库名> pitr.sh verify /绝对路径/只读配置 < 本次标记文件`。配置使用同一仓，日志和锁目录须可写。不要配置外部链接映射。演练使用 PG 默认资源参数，源端参数高于恢复端支持值时可能拒绝。
3. 工具在新目录恢复，不加载源配置，只开私有 Unix socket，同步取 WAL，按指定时间线和名称暂停。只有集群标识和精确回放 LSN 一致且能连接目标库才返回 0。退出停库并清理；异常断电或强杀后销毁演练机。失败时核对仓库日志、目标段及各中间段，修好后重做。真正接管需另走恢复审批与业务对账。

**任何结果均不授权快路径。** 工具不能认证仓库物理位置、标记新鲜度、写屏障或后续保留，也没验证全部业务数据。必须另行证明本次部署绑定、异地独立读回、完整回放和业务验收。全库实恢复也不能假定比原备份快。

## 本地复现

非 root、干净环境、PG18 的 bin 在 PATH 前面，运行 `panel/deploy/pitr/pg18_real_test.sh`。测试建私有 socket 和加密仓，全备后新建合成库并写入 1024 行，标记后删掉该合成库，停掉并移走源目录。恢复应能连接这个仅在中间存在的库；错 LSN、移走中间 WAL 都应失败，补回同一段后应再次成功。测试不连接现网，也没有验证真实 S3 或 WebDAV。
