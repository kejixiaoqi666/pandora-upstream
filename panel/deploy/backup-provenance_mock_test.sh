#!/usr/bin/env bash
# 备份来源核验与往返（真跑 backup-postgres.sh、verify-backup.sh、restore-postgres.sh，封条与核验用真的 pandora backup）：
#   ① 默认安装（没配 WebDAV）的本地备份：backup-postgres.sh 写出归档、校验文件与封条 <归档>.seal（0600），
#      verify-backup.sh 核过，restore-postgres.sh 恢复到别名库成功（备份 → 校验 → 恢复往返）；
#   ② 被换过的归档（校验文件一起改成对得上）、换了 age 私钥的机器、封条被改：核验拒绝，恢复在连库建库之前停下；
#   ③ 既没有封条也没有签名清单：拒绝；有签名清单却没配公钥与可信检查点：拒绝。以上拒绝都不建库、不删库；
#   ④ 配了 WebDAV：封条之后调 pandora backup webdav-upload --webdav-config <配置> <归档> <校验文件>；
#      上传失败时备份记为失败，但已封条的本地这份留着。
# PostgreSQL 客户端与 age 是桩（age 原样透传）；WebDAV 上传由 pandora 的包装脚本记账代答（没有 WebDAV 服务），
# 其余子命令（dir、seal-local、verify-local-seal）交给真的二进制。
# 三个脚本把 deploy.env 与可执行文件按属主与 /proc/self/fd 绑定，要 Linux root：CI 的 deploy-root-mock-tests job 里跑，
# 由它先构建 ./cmd/pandora 并以 PANDORA_TEST_BACKUP_TOOL 传进来。别处只做静态检查。
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
fail() { printf 'backup provenance: %s\n' "$*" >&2; exit 1; }
if [ "$(uname -s)" != Linux ] || [ "$(id -u)" -ne 0 ]; then
  grep -Fq 'run_trusted_executable "$pandora_bin" backup seal-local "$archive" "$checksum" "$PANDORA_BACKUP_AGE_IDENTITY" "$PANDORA_BACKUP_AGE_RECIPIENT"' "$ROOT/deploy/backup-postgres.sh" \
    || fail 'backup-postgres.sh does not seal local backups'
  grep -Fq 'run_trusted_executable "$pandora_bin" backup webdav-upload --webdav-config "$webdav_config" "$archive" "$checksum"' "$ROOT/deploy/backup-postgres.sh" \
    || fail 'backup-postgres.sh does not upload through pandora backup webdav-upload'
  grep -Fq 'backup_dir="$(run_trusted_executable "$pandora_bin" backup dir)"' "$ROOT/deploy/backup-postgres.sh" \
    || fail 'backup-postgres.sh does not take the backup directory from backup.dir'
  grep -Fq 'backup verify-local-seal "$archive" "$checksum" "$seal" "$PANDORA_BACKUP_AGE_IDENTITY"' "$ROOT/deploy/verify-backup.sh" \
    || fail 'verify-backup.sh does not check the local seal'
  grep -Fq 'refusing an archive of unknown origin' "$ROOT/deploy/verify-backup.sh" || fail 'verify-backup.sh accepts archives of unknown origin'
  grep -Fq 'rm -f -- "$archive" "$checksum" "${archive}.seal"' "$ROOT/deploy/backup-postgres.sh" \
    || fail 'backup-postgres.sh leaves an unsealed archive behind when sealing fails'
  if grep -l 'BACKUP_ALLOW_UNSIGNED' "$ROOT"/deploy/*.sh | grep -vq '_test\.sh$'; then fail 'the unsigned approval path is back'; fi
  echo "backup provenance mock: PASS static=PASS runtime=NOT_RUN reason=linux_root_required"
  exit 0
fi
TOOL="${PANDORA_TEST_BACKUP_TOOL:?PANDORA_TEST_BACKUP_TOOL must point at a built pandora binary}"
WORK="$(mktemp -d /root/pandora-backup-provenance.XXXXXX)"
trap 'rm -rf -- "$WORK"' EXIT
chmod 0700 "$WORK"
mkdir -m 0700 "$WORK/deploy" "$WORK/bin" "$WORK/secrets" "$WORK/backups" "$WORK/stub" "$WORK/etc"
for s in backup-postgres.sh verify-backup.sh restore-postgres.sh; do
  install -m 0700 "$ROOT/deploy/$s" "$WORK/deploy/$s"
done
install -m 0755 "$TOOL" "$WORK/bin/pandora-real"
# pandora 的包装：每次调用记一行到 tool.calls；backup webdav-upload 只记账（webdav.fail 在时以 1 退出），
# 其余原样交给真的二进制。脚本按 root 所有、单链接、不可他写核它，所以同样装成 root 0755
cat >"$WORK/bin/pandora" <<WRAP
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"$WORK/tool.calls"
if [ "\${1:-} \${2:-}" = "backup upload-pair" ]; then
  [ -s "\$3.seal" ] && [ -s "\$4" ] && [ ! -e "$WORK/pair.fail" ] || exit 1
  if [ -e "$WORK/pair.old" ]; then echo 'usage: backup'; exit 0; fi
  echo 'backup-pair-v1 verified'
  exit 0
fi
if [ "\${1:-} \${2:-}" = "backup webdav-upload" ]; then
  [ -f "$WORK/webdav.fail" ] && { echo "webdav backup upload failed: probe_failed" >&2; exit 1; }
  # webdav.hold 在时像一次慢上传：一直等到它被删（最多 30 秒）
  for _ in \$(seq 1 300); do [ -e "$WORK/webdav.hold" ] || break; sleep 0.1; done
  echo "webdav backup upload complete: archive=stub bytes=1 sha256=stub"
  exit 0
fi
exec "$WORK/bin/pandora-real" "\$@"
WRAP
chmod 0755 "$WORK/bin/pandora"
# 失败 hook：记一行（备份失败时 backup-postgres.sh 以 backup_failed <退出码> 调它）
printf '#!/bin/sh\necho "$@" >>%s/failure.calls\n' "$WORK" >"$WORK/bin/failure-hook"
chmod 0755 "$WORK/bin/failure-hook"
# backup.dir：真的 pandora backup dir 读 PANDORA_BACKUP_DIR（测试机上没有 /etc/pandora/config.yaml）
export PANDORA_BACKUP_DIR="$WORK/backups"
# 虚构的 age 私钥（X25519 私钥字节 0x01…0x20 与 0x21…0x40 的 Bech32 编码）与推出的收件人；拆开写免得被当成真私钥
KEY1="AGE-SECRET-KEY-""1QYPQXPQ9QCRSSZG2PVXQ6RS0ZQG3YYC5Z5TPWXQERGD3C8G7RUSQGPQYEE"
RCP1=age1q73he0q5yzfu3d64msd3p6rvksnrwjk3d2598mgtmlqt9wrdr37q2vrn72
KEY2="AGE-SECRET-KEY-""1YY3ZXFP9YCNJS2F29VKZ6T30XQCNYVE5X5MRWWPE8GANC0F78AQQ2X9KSF"
printf '# public key: %s\n%s\n' "$RCP1" "$KEY1" >"$WORK/secrets/backup-age.key"
chmod 0600 "$WORK/secrets/backup-age.key"
# 部署脚本的变量文件（生产上是 /etc/pandora/deploy.env）；夹带一行 PATH= 与一行非白名单键，确认解析器不收
cat >"$WORK/etc/deploy.env" <<ENV
POSTGRES_DB=pandora
POSTGRES_PORT=5432
POSTGRES_SUPER_PASSWORD=provenance-fixture
PANDORA_BACKUP_RETENTION_DAYS=14
PANDORA_BACKUP_FAILURE_HOOK=$WORK/bin/failure-hook
PANDORA_BACKUP_AGE_RECIPIENT=$RCP1
PANDORA_BACKUP_AGE_IDENTITY=$WORK/secrets/backup-age.key
PANDORA_BACKUP_BIN=$WORK/bin/pandora
PANDORA_BACKUP_WEBDAV_CONFIG=$WORK/etc/backup-webdav.json
PATH=/nonexistent
UNRELATED_KEY=\$(touch $WORK/env-executed)
ENV
chmod 0600 "$WORK/etc/deploy.env"
export PANDORA_DEPLOY_ENV="$WORK/etc/deploy.env"

# 桩：age 原样透传；pg_dump 吐一段固定内容；pg_restore：--list 读完即可，--schema-only 打印一份本安装的角色计划，
# -d 读完即可；psql 答「角色在」「库不在」；createdb、dropdb 只记账
# age 桩：原样透传；$WORK/age.fail 在时，解密先吐 4 MiB 再以 1 退出（上游在输出之后失败：读完剩余流的写法
# 不许把它吞掉，pipefail 要照样抓到）
cat >"$WORK/stub/age" <<STUB
#!/usr/bin/env bash
decrypt=0
while [ "\$#" -gt 0 ]; do
  case "\$1" in
    --decrypt) decrypt=1; shift ;;
    --recipient|--identity) shift 2 ;;
    -*) shift ;;
    *) if [ "\$decrypt" = 1 ] && [ -f "$WORK/age.fail" ]; then head -c 4194304 "\$1"; exit 1; fi; exec cat "\$1" ;;
  esac
done
exec cat
STUB
# 归档要比管道缓冲（64 KiB）大得多：pg_restore 只读目录就退出时，age 会被 SIGPIPE 打断（panel2 演练撞上的问题）
printf '#!/usr/bin/env bash\nprintf "PGDMP-provenance-fixture-%%s\\n" "$*"\nhead -c 4194304 /dev/zero\n' >"$WORK/stub/pg_dump"
cat >"$WORK/stub/pg_restore" <<STUB
#!/usr/bin/env bash
printf 'pg_restore %s\n' "\$*" >>"$WORK/db.calls"
case " \$* " in
  # --list 与 --schema-only 像真的 pg_restore 一样读完开头就退出，不读到末尾
  *" --schema-only "*) head -c 16 >/dev/null; printf 'ALTER TABLE public.users OWNER TO pandora_owner;\nGRANT SELECT ON TABLE public.users TO pandora_app;\n' ;;
  *" --list"*) head -c 16 >/dev/null ;;
  *) cat >/dev/null ;;
esac
STUB
cat >"$WORK/stub/psql" <<STUB
#!/usr/bin/env bash
printf 'psql %s\n' "\$*" >>"$WORK/db.calls"
case "\$*" in
  *"retention.backup_weekly_full"*) [ -f "$WORK/weekly.on" ] && echo true ;;
  *"FROM pg_catalog.pg_roles"*) echo 1 ;;
  *"SELECT 1 FROM pg_database"*) ;;
  *"SELECT 1"*) echo 1 ;;
esac
exit 0
STUB
# df 桩：$WORK/df.low 在时报备份目录只剩 1 KiB；$WORK/df.low.full 在时只对 full/ 这样报；否则交给真的 df
printf '#!/usr/bin/env bash\nlast="${!#}"\nif [ -f "%s/df.low" ] || { [ -f "%s/df.low.full" ] && [ "${last##*/}" = full ]; }; then printf "Filesystem 1-blocks Used Available Capacity Mounted\\nstub 1000000 999000 1024 99%%%% /\\n"; exit 0; fi\nexec /usr/bin/df "$@"\n' "$WORK" "$WORK" >"$WORK/stub/df"
for c in createdb dropdb; do
  printf '#!/usr/bin/env bash\nprintf "%s %%s\\n" "$*" >>"%s/db.calls"\n' "$c" "$WORK" >"$WORK/stub/$c"
done
chmod 0755 "$WORK/stub/"*
export PATH="$WORK/stub:$PATH"

run() { ( cd "$WORK/deploy" && "$@" ); }
created_db() { grep -E '^createdb .*pandora_recovery|^dropdb ' "$WORK/db.calls" 2>/dev/null || true; }

# --- ① 默认安装的本地备份：写、核、恢复 ---------------------------------------------------------
run ./backup-postgres.sh >"$WORK/backup.out" 2>"$WORK/backup.err" || fail "backup failed: $(cat "$WORK/backup.err")"
archive="$(sed -n 's/^backup complete: //p' "$WORK/backup.out")"
[ -f "$archive" ] && [ -f "$archive.sha256" ] && [ -f "$archive.seal" ] || fail "backup did not write archive, checksum and seal: $(ls -la "$WORK/backups")"
[ "$(stat -c %a "$archive.seal")" = 600 ] || fail "seal mode $(stat -c %a "$archive.seal")"
grep -q '^PANDORA-LOCAL-SEAL-V1 [0-9a-f]\{64\}$' "$archive.seal" || fail "seal format: $(cat "$archive.seal")"
run ./verify-backup.sh "$archive" >"$WORK/verify.out" 2>"$WORK/verify.err" || fail "own backup not verified: $(cat "$WORK/verify.err")"
: >"$WORK/db.calls"
run env PANDORA_RESTORE_CONFIRM=RESTORE:pandora_recovery ./restore-postgres.sh --archive "$archive" --target-db pandora_recovery \
  >"$WORK/restore.out" 2>"$WORK/restore.err" || fail "own backup not restored: $(cat "$WORK/restore.err")"
grep -Fq "restore complete: $archive -> database pandora_recovery" "$WORK/restore.out" || fail "restore output: $(cat "$WORK/restore.out")"
grep -q '^createdb .*--owner=pandora_owner pandora_recovery$' "$WORK/db.calls" || fail "restore did not create the target: $(cat "$WORK/db.calls")"
# 演练库与正式恢复同参数：带同一个库属主
grep -q '^createdb --template=template0 --encoding=UTF8 --owner pandora_owner pandora_verify_' "$WORK/db.calls" \
  || fail "rehearsal database without the same owner: $(cat "$WORK/db.calls")"

# --- ② 被换过、换了私钥、封条被改：拒绝，且不建库不删库 --------------------------------------------
refuse() { # <说明> <期望的提示> <命令…>
  local what="$1" want="$2"; shift 2
  : >"$WORK/db.calls"
  if run "$@" >"$WORK/r.out" 2>"$WORK/r.err"; then fail "$what was accepted"; fi
  grep -Fq "$want" "$WORK/r.err" || fail "$what: unexpected refusal: $(cat "$WORK/r.err")"
  [ -z "$(created_db)" ] || fail "$what reached createdb/dropdb: $(created_db)"
}
cp -p "$archive" "$WORK/archive.orig"; cp -p "$archive.sha256" "$WORK/sha.orig"; cp -p "$archive.seal" "$WORK/seal.orig"
printf 'PGDMP-swapped-archive\n' >"$archive"
( cd "$WORK/backups" && sha256sum "$(basename "$archive")" >"$(basename "$archive").sha256" )
refuse 'a swapped archive (with a matching checksum)' 'local backup seal verification failed' ./verify-backup.sh "$archive"
refuse 'restoring a swapped archive' 'local backup seal verification failed' \
  env PANDORA_RESTORE_CONFIRM=RESTORE:pandora_recovery ./restore-postgres.sh --archive "$archive" --target-db pandora_recovery
cp -p "$WORK/archive.orig" "$archive"; cp -p "$WORK/sha.orig" "$archive.sha256"
cp -p "$WORK/secrets/backup-age.key" "$WORK/key.orig"
printf '%s\n' "$KEY2" >"$WORK/secrets/backup-age.key"
refuse 'a backup sealed by another identity' 'local backup seal verification failed' ./verify-backup.sh "$archive"
cp -p "$WORK/key.orig" "$WORK/secrets/backup-age.key"
sed -i 's/ \(.\)/ f\1/; s/^\(PANDORA-LOCAL-SEAL-V1 .\{64\}\).*/\1/' "$archive.seal"
refuse 'a tampered seal' 'local backup seal verification failed' ./verify-backup.sh "$archive"
cp -p "$WORK/seal.orig" "$archive.seal"
run ./verify-backup.sh "$archive" >/dev/null 2>&1 || fail 'the restored original no longer verifies'

# age 在吐出数据之后失败：核验与恢复都拒绝，不建库
: >"$WORK/age.fail"
refuse 'an age failure after output (verify)' 'age decryption or pg_restore TOC verification failed' ./verify-backup.sh "$archive"
refuse 'an age failure after output (restore)' 'age decryption or pg_restore TOC verification failed' \
  env PANDORA_RESTORE_CONFIRM=RESTORE:pandora_recovery ./restore-postgres.sh --archive "$archive" --target-db pandora_recovery
rm -f "$WORK/age.fail"

# 封不上（私钥权限不对）：备份失败，刚发布的归档与校验文件撤掉，不留一份恢复不了的「备份」
before="$(ls "$WORK/backups")"
chmod 0644 "$WORK/secrets/backup-age.key"
if run ./backup-postgres.sh >"$WORK/b2.out" 2>"$WORK/b2.err"; then fail 'a backup that could not be sealed was reported as complete'; fi
grep -Fq 'sealing the local backup failed' "$WORK/b2.err" || fail "unexpected backup failure: $(cat "$WORK/b2.err")"
[ "$(ls "$WORK/backups")" = "$before" ] || fail "an unsealed backup was left behind: $(ls -la "$WORK/backups")"
chmod 0600 "$WORK/secrets/backup-age.key"
# 私钥和 .env 的收件人对不上（另存后放回了别的私钥）：同样不封、撤掉
before="$(ls "$WORK/backups")"
cp -p "$WORK/secrets/backup-age.key" "$WORK/key.keep"
printf '%s\n' "$KEY2" >"$WORK/secrets/backup-age.key"
if run ./backup-postgres.sh >"$WORK/b3.out" 2>"$WORK/b3.err"; then fail 'a backup sealed with a key that does not match the recipient'; fi
grep -Fq 'sealing the local backup failed' "$WORK/b3.err" || fail "unexpected backup failure: $(cat "$WORK/b3.err")"
[ "$(ls "$WORK/backups")" = "$before" ] || fail "a backup with a mismatched key was left behind: $(ls -la "$WORK/backups")"
cp -p "$WORK/key.keep" "$WORK/secrets/backup-age.key"

# --- ③ 来路不明：没有封条也没有签名清单；有清单没配公钥 ------------------------------------------------
rm -f "$archive.seal"
refuse 'an archive with neither seal nor manifest' 'refusing an archive of unknown origin' ./verify-backup.sh "$archive"
printf '{}' >"${archive%.dump.age}.manifest.json"; chmod 0600 "${archive%.dump.age}.manifest.json"
refuse 'a manifest without the public key' 'PANDORA_BACKUP_MANIFEST_PUBLIC_KEY is required' ./verify-backup.sh "$archive"
if grep -l 'BACKUP_ALLOW_UNSIGNED' "$ROOT"/deploy/*.sh | grep -vq '_test\.sh$'; then fail 'the unsigned approval path is back'; fi
rm -f "${archive%.dump.age}.manifest.json"
cp -p "$WORK/seal.orig" "$archive.seal"

# --- ④ 配了 WebDAV：封条之后上传；上传失败记为失败，已封条的本地这份留着 ----------------------------
grep -q '^backup webdav-upload' "$WORK/tool.calls" && fail 'webdav-upload ran without a WebDAV config'
[ ! -e "$WORK/env-executed" ] || fail 'deploy.env was executed instead of parsed'
printf '{}\n' >"$WORK/etc/backup-webdav.json"; chmod 0600 "$WORK/etc/backup-webdav.json"
: >"$WORK/tool.calls"
run ./backup-postgres.sh >"$WORK/w.out" 2>"$WORK/w.err" || fail "backup with WebDAV failed: $(cat "$WORK/w.err")"
grep -Eq '^backup timing: stage=webdav seconds=[0-9]+ rc=0$' "$WORK/w.err" || fail 'missing WebDAV timing'
up="$(sed -n 's/^backup complete: //p' "$WORK/w.out")"
[ -f "$up.seal" ] || fail 'the uploaded backup was not sealed'
grep -qx "backup webdav-upload --webdav-config $WORK/etc/backup-webdav.json $up $up.sha256" "$WORK/tool.calls" \
  || fail "webdav-upload arguments: $(cat "$WORK/tool.calls")"
# 封条在上传之前：没封条的归档不出这台机器
[ "$(grep -n '^backup seal-local' "$WORK/tool.calls" | cut -d: -f1)" -lt "$(grep -n '^backup webdav-upload' "$WORK/tool.calls" | cut -d: -f1)" ] \
  || fail "upload ran before the seal: $(cat "$WORK/tool.calls")"
: >"$WORK/webdav.fail"
if run ./backup-postgres.sh >"$WORK/wf.out" 2>"$WORK/wf.err"; then fail 'a failed WebDAV upload was reported as a complete backup'; fi
grep -Fq 'offsite WebDAV upload failed; the sealed local backup' "$WORK/wf.err" || fail "unexpected upload failure: $(cat "$WORK/wf.err")"
kept="$(sed -n 's/.*the sealed local backup \([^ ]*\) is kept.*/\1/p' "$WORK/wf.err")"
[ -f "$kept" ] && [ -f "$kept.sha256" ] && [ -f "$kept.seal" ] || fail "the local backup was not kept after the upload failed: $kept"
run ./verify-backup.sh "$kept" >/dev/null 2>&1 || fail 'the kept local backup does not verify'
# --- ⑤ --local-only 不传异地、不跑异地 hook --------------------------------------------------------
printf '{}\n' >"$WORK/etc/backup-webdav.json"; chmod 0600 "$WORK/etc/backup-webdav.json"
: >"$WORK/tool.calls"
run ./backup-postgres.sh --local-only >"$WORK/lo.out" 2>"$WORK/lo.err" || fail "local-only backup failed: $(cat "$WORK/lo.err")"
lo="$(sed -n 's/^backup complete: //p' "$WORK/lo.out")"
[ -f "$lo" ] && [ -f "$lo.seal" ] || fail 'the local-only backup was not written and sealed'
grep -q '^backup webdav-upload' "$WORK/tool.calls" && fail '--local-only still uploaded offsite'
if run ./backup-postgres.sh --bogus >/dev/null 2>"$WORK/bogus.err"; then fail 'an unknown argument was accepted'; fi
grep -Fq 'usage: backup-postgres.sh' "$WORK/bogus.err" || fail "unexpected usage error: $(cat "$WORK/bogus.err")"
rm -f "$WORK/etc/backup-webdav.json" "$WORK/webdav.fail"

# --- ⑥ 核心备份排除遥测明细的数据，--full 不排除；都用 zstd ------------------------------------------
# pg_dump 桩把自己的参数写进转储开头，age 桩原样透传：归档里就是这次 pg_dump 的参数
grep -aq -- '--exclude-table-data=public.node_traffic_reports' "$lo" && grep -aq -- '--exclude-table-data=public.access_daily' "$lo" \
  || fail "the core backup does not exclude telemetry data: $(head -c 300 "$lo")"
grep -aq -- '--exclude-table-data=public.subscription_usage_daily' "$lo" && fail 'the core backup excludes subscription_usage_daily (it is core)'
grep -aq -- '--compress=zstd' "$lo" || fail 'the core backup is not zstd-compressed'
n_ex="$(head -c 4096 "$lo" | grep -ao -- '--exclude-table-data=' | wc -l)"
[ "$n_ex" = "$("$TOOL" backup telemetry-tables | wc -l)" ] || fail "excluded $n_ex tables, the list has $("$TOOL" backup telemetry-tables | wc -l)"
run ./backup-postgres.sh --full >"$WORK/full.out" 2>"$WORK/full.err" || fail "full backup failed: $(cat "$WORK/full.err")"
full="$(sed -n 's/^backup complete: //p' "$WORK/full.out")"
[ "$(dirname "$full")" = "$WORK/backups/full" ] && [ -f "$full.seal" ] || fail "full backup not sealed under full/: $full"
[ "$(stat -c %a "$WORK/backups/full")" = 700 ] || fail 'full/ is not 0700'
grep -aq -- '--exclude-table-data' "$full" && fail 'the full backup excludes tables'
run ./verify-backup.sh "$full" >/dev/null 2>"$WORK/vf.err" || fail "the full backup does not verify: $(cat "$WORK/vf.err")"
for _ in 1 2; do run ./backup-postgres.sh --full >/dev/null 2>&1 || fail 'extra full backup failed'; done
[ "$(find "$WORK/backups/full" -name '*.dump.age' | wc -l)" = 2 ] || fail "full backups kept: $(ls "$WORK/backups/full")"
[ ! -e "$full" ] && [ ! -e "$full.seal" ] || fail 'the oldest full backup was kept'

# --- ⑦ 预估不足不开始：空闲不到上一份的 1.5 倍，什么都不写，留 .space-short，失败 hook 被调 ------------
before="$(ls "$WORK/backups")"
: >"$WORK/df.low"; : >"$WORK/failure.calls"
if run ./backup-postgres.sh >"$WORK/sp.out" 2>"$WORK/sp.err"; then fail 'a backup started without enough free space'; fi
grep -Fq 'not enough free space' "$WORK/sp.err" || fail "unexpected space failure: $(cat "$WORK/sp.err")"
[ -f "$WORK/backups/.space-short" ] || fail 'no .space-short marker'
[ "$(ls "$WORK/backups")" = "$before" ] || fail "something was written without enough space: $(ls -la "$WORK/backups")"
ls -A "$WORK/backups" | grep -q '^\.pandora-postgres-' && fail 'a work directory was left behind'
grep -q '^backup_failed 1$' "$WORK/failure.calls" || fail "failure hook: $(cat "$WORK/failure.calls")"
rm -f "$WORK/df.low"
run ./backup-postgres.sh >/dev/null 2>&1 || fail 'backup after freeing space failed'
[ ! -e "$WORK/backups/.space-short" ] || fail '.space-short not cleared after a successful backup'
# 全量没空间：留单独的 .full-space-short（状态页不说核心备份没开始），全量做成后清掉
: >"$WORK/df.low.full"
if run ./backup-postgres.sh --full >/dev/null 2>"$WORK/fsp.err"; then fail 'a full backup started without enough free space'; fi
grep -Fq 'not enough free space' "$WORK/fsp.err" || fail "unexpected full space failure: $(cat "$WORK/fsp.err")"
[ -f "$WORK/backups/.full-space-short" ] && [ ! -e "$WORK/backups/.space-short" ] || fail "full space failure marked the wrong thing: $(ls -A "$WORK/backups")"
rm -f "$WORK/df.low.full"
run ./backup-postgres.sh --full >/dev/null 2>&1 || fail 'full backup after freeing space failed'
[ ! -e "$WORK/backups/.full-space-short" ] || fail '.full-space-short not cleared after a successful full backup'

# --- ⑧ 异地结果标记：没配异地不留任何标记（系统状态页不告警）；配了传成 .offsite-ok、没传成 .offsite-failed ---
rm -f "$WORK/backups/.offsite-ok" "$WORK/backups/.offsite-failed"
run ./backup-postgres.sh >/dev/null 2>&1 || fail 'backup without offsite failed'
[ ! -e "$WORK/backups/.offsite-ok" ] && [ ! -e "$WORK/backups/.offsite-failed" ] || fail 'offsite markers written without offsite configured'
printf '{}\n' >"$WORK/etc/backup-webdav.json"; chmod 0600 "$WORK/etc/backup-webdav.json"
run ./backup-postgres.sh >/dev/null 2>&1 || fail 'backup with offsite failed'
[ -e "$WORK/backups/.offsite-ok" ] && [ ! -e "$WORK/backups/.offsite-failed" ] || fail 'no .offsite-ok after an upload'
: >"$WORK/webdav.fail"
if run ./backup-postgres.sh >/dev/null 2>&1; then fail 'failed upload reported as success'; fi
[ -e "$WORK/backups/.offsite-failed" ] || fail 'no .offsite-failed after a failed upload'
rm -f "$WORK/webdav.fail" "$WORK/etc/backup-webdav.json"

# 远端 hook 同步等到结果，失败不能刷新成功标记。
printf '#!/bin/sh\nsleep 1\ntest -f "$1.seal" && test -f "$2" && test ! -f "%s/hook.fail"\n' "$WORK" >"$WORK/bin/remote-hook"
chmod 0755 "$WORK/bin/remote-hook"
printf 'PANDORA_BACKUP_REMOTE_HOOK=%s/bin/remote-hook\n' "$WORK" >>"$WORK/etc/deploy.env"
rm -f "$WORK/backups/.offsite-ok" "$WORK/backups/.offsite-failed"
: >"$WORK/hook.fail"
if run ./backup-postgres.sh >"$WORK/h.out" 2>"$WORK/h.err"; then fail 'remote hook failure ignored'; fi
grep -Eq '^backup timing: stage=remote-hook seconds=[1-9][0-9]* rc=1$' "$WORK/h.err" || fail 'missing failed hook timing'
[ -e "$WORK/backups/.offsite-failed" ] && [ ! -e "$WORK/backups/.offsite-ok" ] || fail 'wrong hook failure markers'
rm -f "$WORK/hook.fail"
run ./backup-postgres.sh >"$WORK/h.out" 2>"$WORK/h.err" || fail 'remote hook failed'
grep -Eq '^backup timing: stage=remote-hook seconds=[1-9][0-9]* rc=0$' "$WORK/h.err" || fail 'missing successful hook timing'
[ -e "$WORK/backups/.offsite-ok" ] || fail 'missing hook success marker'
sed -i '/^PANDORA_BACKUP_REMOTE_HOOK=/d' "$WORK/etc/deploy.env"

echo 'PANDORA_BACKUP_REMOTE_HOOK=managed-pair' >>"$WORK/etc/deploy.env"
: >"$WORK/tool.calls"
touch "$WORK/etc/backup-webdav.json"
if run ./backup-postgres.sh >"$WORK/h.out" 2>"$WORK/h.err"; then fail 'mixed upload modes accepted'; fi
rm "$WORK/etc/backup-webdav.json" "$WORK/backups/.offsite-ok"
touch "$WORK/pair.fail"
if run ./backup-postgres.sh >"$WORK/h.out" 2>"$WORK/h.err"; then fail 'managed upload failure ignored'; fi
[[ -e $WORK/backups/.offsite-failed && ! -e $WORK/backups/.offsite-ok ]] || fail 'managed upload failure markers'
rm "$WORK/pair.fail"
touch "$WORK/pair.old"
if run ./backup-postgres.sh >"$WORK/h.out" 2>"$WORK/h.err"; then fail 'old binary help accepted'; fi
[[ ! -e $WORK/backups/.offsite-ok ]] || fail 'old binary marked success'
rm "$WORK/pair.old"
run ./backup-postgres.sh >"$WORK/h.out" 2>"$WORK/h.err" || fail 'managed upload failed'
[[ -e $WORK/backups/.offsite-ok && $(grep -c '^backup upload-pair ' "$WORK/tool.calls") == 3 ]] || fail 'managed upload count'
grep -q '^backup webdav-upload ' "$WORK/tool.calls" && fail 'signed WebDAV also called'
sed -i '/^PANDORA_BACKUP_REMOTE_HOOK=/d' "$WORK/etc/deploy.env"

# --- ⑨ 留存：2 天内的每份都留，再往前每天（UTC 日）留最新一份、留到 14 天（连同校验文件与封条删）；别的文件不碰 ---
mk_old() { local a="$WORK/backups/pandora-postgres-$1.dump.age"; printf 'x' >"$a"; printf 'x' >"$a.sha256"; printf 'x' >"$a.seal"; }
has() { [ -e "$WORK/backups/pandora-postgres-$1.dump.age" ]; }
gone() { [ ! -e "$WORK/backups/pandora-postgres-$1.dump.age" ] && [ ! -e "$WORK/backups/pandora-postgres-$1.dump.age.seal" ]; }
# d4 用 4 天前：3 天前会在 UTC 午夜第一分钟与下面 2 天分界那两份落在同一天
d13="$(date -u -d '-13 days' +%Y%m%d)"; d4="$(date -u -d '-4 days' +%Y%m%d)"
in1="$(date -u -d '-1 day' +%Y%m%dT%H%M%SZ)"; in2="$(date -u -d '-1 day -1 hour' +%Y%m%dT%H%M%SZ)"
# 2 天分界前后各一份：分界后那份占住了这一天，分界前同一天的那份要删（两份不在同一个 UTC 日时不核这一条）
edge_in="$(date -u -d '-2 days +1 minute' +%Y%m%dT%H%M%SZ)"; edge_out="$(date -u -d '-2 days -1 minute' +%Y%m%dT%H%M%SZ)"
for x in 20200101T000000Z "${d13}T060000Z" "${d13}T180000Z" "${d4}T010000Z" "${d4}T020000Z" "$in1" "$in2" "$edge_in" "$edge_out"; do mk_old "$x"; done
# 没有封条的归档（断电留下的）不占当天的名额：同一天较早的完整备份照留；它自己按 14 天留，更旧的删
mk_part() { local a="$WORK/backups/pandora-postgres-$1.dump.age"; printf 'x' >"$a"; printf 'x' >"$a.sha256"; }
mk_part "${d4}T030000Z"; mk_part 20200102T000000Z
: >"$WORK/backups/unrelated.txt"
run ./backup-postgres.sh >/dev/null 2>&1 || fail 'backup for retention failed'
gone 20200101T000000Z || fail 'an archive older than 14 days was kept'
has "${d13}T180000Z" && gone "${d13}T060000Z" || fail "13 days ago: only the newest of the day should stay: $(ls "$WORK/backups")"
has "${d4}T020000Z" && gone "${d4}T010000Z" || fail "4 days ago: only the newest sealed archive of the day should stay: $(ls "$WORK/backups")"
has "${d4}T030000Z" && gone 20200102T000000Z || fail "unsealed archives: keep within 14 days, drop older: $(ls "$WORK/backups")"
has "$in1" && has "$in2" && has "$edge_in" || fail "an archive within 2 days was deleted: $(ls "$WORK/backups")"
if [ "${edge_in:0:8}" = "${edge_out:0:8}" ]; then
  gone "$edge_out" || fail "just past 2 days, on a day that already has a newer archive: should be deleted: $(ls "$WORK/backups")"
fi
[ -e "$WORK/backups/unrelated.txt" ] || fail 'retention removed a file it did not write'

# --- ⑩ 每周全量：后台开关开着、最新一份全量满 7 天（差半小时以内也算）才做；--local-only 不做 ---------------------------
find "$WORK/backups/full" -name 'pandora-postgres-*' -delete
: >"$WORK/weekly.on"
run ./backup-postgres.sh --local-only >/dev/null 2>&1 || fail 'local-only with weekly on failed'
[ -z "$(ls "$WORK/backups/full")" ] || fail '--local-only made a weekly full backup'
run ./backup-postgres.sh >"$WORK/wk.out" 2>&1 || fail "weekly full failed: $(cat "$WORK/wk.out")"
grep -q '^weekly full backup complete: ' "$WORK/wk.out" || fail "no weekly full: $(cat "$WORK/wk.out")"
grep -q "^backup complete: $WORK/backups/pandora-postgres-" "$WORK/wk.out" || fail 'the reported archive is not the core one'
run ./backup-postgres.sh >"$WORK/wk2.out" 2>&1 || fail 'second run failed'
grep -q '^weekly full' "$WORK/wk2.out" && fail 'a weekly full was made again right after one'
# 每小时都跑：6 天 22 小时前的全量还不到一周，不做（按每天一次时的 6 天算就会多做）；6 天 23 时 45 分前的做
find "$WORK/backups/full" -name 'pandora-postgres-*' -delete
head -c 1000 /dev/zero >"$WORK/backups/full/pandora-postgres-$(date -u -d '-6 days -22 hours' +%Y%m%dT%H%M%SZ).dump.age"
run ./backup-postgres.sh >"$WORK/wk5.out" 2>&1 || fail "run with a 6d22h-old full failed: $(cat "$WORK/wk5.out")"
grep -q '^weekly full' "$WORK/wk5.out" && fail 'a weekly full was made although the last one is under 7 days old'
find "$WORK/backups/full" -name 'pandora-postgres-*' -delete
head -c 1000 /dev/zero >"$WORK/backups/full/pandora-postgres-$(date -u -d '-6 days -23 hours -45 minutes' +%Y%m%dT%H%M%SZ).dump.age"
run ./backup-postgres.sh >"$WORK/wk6.out" 2>&1 || fail "run with a 6d23h45m-old full failed: $(cat "$WORK/wk6.out")"
grep -q '^weekly full backup complete: ' "$WORK/wk6.out" || fail "no weekly full 15 minutes before the week is up: $(cat "$WORK/wk6.out")"
# 每周全量没空间：核心备份照常写出、不留 .space-short，全量留 .full-space-short，整次以失败退出；开关关掉后标记清掉
# 留一份 8 天前的全量（100 KB）：该做新的一份，且按它估大小（full/ 空着时按库大小估，桩库估出 0）
find "$WORK/backups/full" -name 'pandora-postgres-*' -delete
head -c 100000 /dev/zero >"$WORK/backups/full/pandora-postgres-$(date -u -d '-8 days' +%Y%m%dT%H%M%SZ).dump.age"
: >"$WORK/df.low.full"
core_before="$(find "$WORK/backups" -maxdepth 1 -name 'pandora-postgres-*.dump.age' | wc -l)"
if run ./backup-postgres.sh >"$WORK/wk4.out" 2>&1; then fail "weekly full without space reported success: $(cat "$WORK/wk4.out")"; fi
[ "$(find "$WORK/backups" -maxdepth 1 -name 'pandora-postgres-*.dump.age' | wc -l)" -gt "$core_before" ] || fail 'the core backup was not written when only full/ was short'
[ -f "$WORK/backups/.full-space-short" ] && [ ! -e "$WORK/backups/.space-short" ] || fail "weekly full space failure marked the wrong thing: $(ls -A "$WORK/backups")"
rm -f "$WORK/df.low.full"
rm -f "$WORK/weekly.on"
run ./backup-postgres.sh >"$WORK/wk3.out" 2>&1 || fail 'run with weekly off failed'
[ ! -e "$WORK/backups/.full-space-short" ] || fail '.full-space-short kept after the weekly switch was turned off'

# --- ⑪ 维护锁：传异地期间不拿锁，升级前的 --local-only 不用等上传；锁被占着时等，不失败 --------------------
printf '{}\n' >"$WORK/etc/backup-webdav.json"; chmod 0600 "$WORK/etc/backup-webdav.json"
: >"$WORK/webdav.hold"; : >"$WORK/tool.calls"
run ./backup-postgres.sh >"$WORK/slow.out" 2>&1 &
slow=$!
for _ in $(seq 1 100); do grep -q '^backup webdav-upload' "$WORK/tool.calls" && break; sleep 0.1; done
grep -q '^backup webdav-upload' "$WORK/tool.calls" || fail 'the slow upload did not start'
started=$SECONDS
run ./backup-postgres.sh --local-only >"$WORK/lo2.out" 2>&1 || fail "--local-only failed while an upload was running: $(cat "$WORK/lo2.out")"
[ -e "$WORK/webdav.hold" ] && (( SECONDS - started < 20 )) || fail '--local-only waited for the upload to finish'
rm -f "$WORK/webdav.hold"
wait "$slow" || fail "the slow upload run failed: $(cat "$WORK/slow.out")"
rm -f "$WORK/etc/backup-webdav.json"
flock /run/pandora-maintenance/database-maintenance.lock sleep 3 &
holder=$!
sleep 0.5
run ./backup-postgres.sh --local-only >"$WORK/lo3.out" 2>&1 || fail "--local-only failed instead of waiting for the lock: $(cat "$WORK/lo3.out")"
wait "$holder"
echo "backup provenance mock: PASS"
