# 升级前在临时库里演练（install 前，尤其是没有安装记录的旧装法）

prod-ops skill 的一部分，只在要演练时打开；红线照同目录的 `SKILL.md`。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
REHEARSE_MIGRATIONS_VERIFIED=<V> bash .agents/skills/prod-ops/rehearse.sh run <发布包.tar.gz>   # 同目录要有 <包>.sha256
```

`rehearse.sh` 在面板机上起一个只有 unix 套接字的临时 PostgreSQL 18（`/var/lib/pandora-rehearse`，发布包里的调参），把最新一份加密备份核封条、解密、恢复进去，给遥测表造与线上同量级的数据，再用发布包里的程序 `migrate verify` → `migrate up`（逐个迁移耗时）→ 账本巡检、关键表行数与余额合计、表结构与新建库对照 → `migrate down --to` 升级前的号 → 再 up。经 systemd-run 跑（SSH 断了照样跑完，CPU、IO 权重压低），成功、失败、被停都清掉临时库和解密出来的备份；`rehearse.sh cleanup` 可重复跑。不连线上库（只读查一次遥测行数与迁移最高号）、不停服务、不改配置。备份里的迁移最高号与线上不同（备份之后又跑过迁移）时拒绝，要先做一份新备份（【写】，直接做）。`REHEARSE_MIGRATIONS_VERIFIED` 只给临时库用，含义同 RUNBOOK 第 23 章。开始前要求分区空闲不少于线上库体积的 3 倍，解密、恢复、新建对照库、每次 `migrate up` 之后再核一次绝对剩余，低于「线上库体积 + 1 GiB」（够线上库在演练期间涨一倍再加日志）就停下清理。升级后（与再次升级后）「流量上报留档」生效的天数（有行取行，没有取缺省 7）装不下库里所有干净的上报（invalid_count、unlisted_count 都是 0，与迁移 00211 同一口径）就判失败，并报出会被删掉的行数，不管发布包带不带那个迁移：那样上线后 worker 第一次清理（03:44 UTC）会删掉它们。退回后与升级前严格比较，所以种设置的迁移的 Down 必须删掉自己种的那一行（00211 就是这样）。往面板机写任何文件之前先 `prepare`（脚本经 `bash -s` 从 stdin 传过去）：占锁，核演练目录（规范路径、没有软链接、上级属 root、与线上目录不重叠、已有的必须带标记，不给陌生目录补标记）与工具目录，都过了才建目录、删旧的 `in/`。手工 `cleanup` 碰到还没有 host pid、不到 20 分钟的锁就拒绝（可能正在上传）。中途要停：`systemctl stop <单元>`（信号发给整个 cgroup，`pg_restore`、临时库一起停，再跑 ExecStopPost 清理）；只给 bash 发 TERM 时它要等手上的 `pg_restore` 或 `migrate` 跑完才处理信号、进清理。在面板机上跑演练不用问（xiaobai 12-19 定：拦不住东西的确认去掉）：它占的 CPU、IO 已压低权重，磁盘余量由脚本自己核，解密的备份跑完即清。这一次 install 回不到旧版时的手动回滚见 RUNBOOK 第 21 章「旧装法的面板机第一次 install：手动回滚」。
