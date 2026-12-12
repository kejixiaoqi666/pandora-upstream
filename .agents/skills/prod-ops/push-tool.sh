# deploy.sh 与 prod-upgrade.sh（只在 apply 面板升级时推 node-round.sh）共用（source，不单独跑）：把本检出里的脚本传到面板机的 /var/lib/pandora-upgrade/tool/（root 0700）。
#
# 旧检出不许覆盖新脚本：面板机上每个文件旁记一份来历 <名>.src（传它的检出 HEAD 的提交时间、提交号、文件 sha256）。
# 面板机上那份与本地内容不同、来历与它对得上、且来历的提交时间比本检出 HEAD 晚时拒绝，一个文件都不换（返回 1）。
# 12-10 一个停在早上 main 的检出跑 round-status，传上去的旧 node-round.sh 不认定时器调的 tick，节点取样停了 19 分钟。
# 内容相同的不换（旧检出里没改过的脚本照常能用），来历缺了或更旧时补记；没有来历、来历与文件对不上（被不带这道检查的
# 旧检出传过）时照旧覆盖：分不出谁新，不拦着用新检出修好。
#
# 先传进这次独有的暂存目录，再在面板机上持锁（tool/.push.lock）一次做完：核对整批、都允许才逐个 mv 换上、记来历。
# 核对与换上不分开，两个检出同时传时旧的那个不会在新的核对之后把它盖回去。
# 远端脚本只用 POSIX sh（面板机 root 的登录 shell 不一定是 bash）。

# 建暂存目录，打印它的名字
push_tool_stage='set -eu
d=/var/lib/pandora-upgrade/tool
install -d -m 0711 /var/lib/pandora-upgrade; install -d -m 0700 "$d"
basename "$(mktemp -d "$d/.push.XXXXXXXX")"'

# 前面拼上 s=<暂存目录名>; 。标准输入每行「文件名 sha256 提交时间 提交号」。有一个不许覆盖就退出码 3，什么都不换
push_tool_commit='set -eu
num() { case "$1" in "" | *[!0-9]*) return 1 ;; esac; }
d=/var/lib/pandora-upgrade/tool
st="$d/$s"
[ -d "$st" ] || { echo "push-tool: 暂存目录 $s 不在" >&2; exit 1; }
trap "rm -rf -- \"$st\"" EXIT
cat >"$st/.list"
exec 9>"$d/.push.lock"
flock -w 120 9 || { echo "push-tool: 两分钟没等到上传锁（别的检出在传）" >&2; exit 1; }
bad=0
while read -r n s t c; do
  [ -f "$st/$n" ] && [ "$(sha256sum "$st/$n" | cut -c1-64)" = "$s" ] || { echo "push-tool: 传上去的 $n 不完整" >&2; exit 1; }
  f="$d/$n"
  [ -f "$f" ] || continue
  cur="$(sha256sum "$f" | cut -c1-64)"
  [ "$cur" != "$s" ] || continue
  rt="" rc="" rs=""
  [ ! -f "$f.src" ] || read -r rt rc rs <"$f.src" || true
  if [ "$rs" = "$cur" ] && num "$rt" && [ "$rt" -gt "$t" ]; then
    echo "push-tool: 面板机上的 $n 来自提交 $(printf %.9s "$rc")（$(date -u -d "@$rt" +%FT%TZ)），比本检出 HEAD $(printf %.9s "$c")（$(date -u -d "@$t" +%FT%TZ)）新" >&2
    bad=1
  fi
done <"$st/.list"
[ "$bad" = 0 ] || exit 3
while read -r n s t c; do
  f="$d/$n"
  if [ ! -f "$f" ] || [ "$(sha256sum "$f" | cut -c1-64)" != "$s" ]; then
    chmod 0700 "$st/$n"; mv -f -- "$st/$n" "$f"
  fi
  rt="" rc="" rs=""
  [ ! -f "$f.src" ] || read -r rt rc rs <"$f.src" || true
  if [ "$rs" != "$s" ] || ! num "$rt" || [ "$rt" -lt "$t" ]; then
    printf "%s %s %s\n" "$t" "$c" "$s" >"$f.src.tmp" && mv -f -- "$f.src.tmp" "$f.src"
  fi
done <"$st/.list"'

push_tool() { # <本地文件>…（都在同一个 git 检出里）
  local head lines="" f stage rc=0
  head="$(git -C "$(dirname "$1")" log -1 --format='%ct %H' HEAD 2>/dev/null)" \
    || { echo "push-tool: $(dirname "$1") 不在 git 检出里，判断不了新旧，不传" >&2; return 1; }
  for f in "$@"; do lines+="$(basename "$f") $(sha256sum "$f" | cut -c1-64) $head"$'\n'; done
  stage="$(ssh -n prod "$push_tool_stage")" && [[ "$stage" =~ ^\.push\.[A-Za-z0-9]+$ ]] \
    || { echo "push-tool: 面板机上建不了暂存目录" >&2; return 1; }
  if ! scp -q "$@" "prod:/var/lib/pandora-upgrade/tool/$stage/"; then
    ssh -n prod "rm -rf -- /var/lib/pandora-upgrade/tool/$stage" || true
    echo "push-tool: 传不上去" >&2; return 1
  fi
  printf '%s' "$lines" | ssh prod "s=$stage; $push_tool_commit" || rc=$?
  [ "$rc" != 3 ] || echo "push-tool: 本检出比面板机上的脚本旧，什么都没换。先更新检出（git fetch origin && git checkout --detach origin/main，或 git pull --ff-only）再跑" >&2
  return "$rc"
}
