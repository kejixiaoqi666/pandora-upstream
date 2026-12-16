#!/usr/bin/env bash
set -euo pipefail
# 热切换只更新前端。dev 和发版各自重新查在跑的程序，查询失败不能当成首次部署。
if [[ $1 == inflight ]]; then
  # 发布队列一次交接一版。只猜逻辑生产版之后、已进 main 且在本提交之前的最新正式标签。
  logical=$(bash .agents/skills/release/release.sh production-base)
  [[ -n $logical ]] || exit 0
  base=''
  tags=$(git tag -l 'v*' --merged HEAD^ --sort=-v:refname)
  while read -r tag; do
    [[ $tag != "$logical" ]] || break
    [[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || continue
    git show-ref --verify --quiet "refs/tags/prod-failed/$tag" && continue
    git merge-base --is-ancestor "refs/tags/$tag" refs/remotes/origin/main || continue
    base=$tag
    break
  done <<< "$tags"
  [[ -n $base ]] || { echo '没有在途整包'; exit 0; }
else
  base="$(bash .agents/skills/release/release.sh production-binary-base)"
fi
if [ -z "$base" ]; then
  logical=$(bash .agents/skills/release/release.sh production-base)
  [[ -z $logical ]] || { echo "::error::生产版 $logical 缺少程序基准"; exit 1; }
  base=$(gh release list --exclude-drafts --limit 100 --json tagName --jq '.[].tagName' | while read -r tag; do
    if git merge-base --is-ancestor "refs/tags/$tag" HEAD^; then echo "$tag"; break; fi
  done)
fi
digest=""
if [ -n "$base" ]; then
  [[ $base =~ ^v[0-9A-Za-z._-]+$ ]]
  git merge-base --is-ancestor "refs/tags/$base" HEAD^
  name="pandora-panel_${base}_linux_${ARCH}"
  commit=$(git rev-parse --verify "refs/tags/$base^{commit}")
  # 刚打标签时 Release 还不存在。只在预测那一路等，最多等十分钟。
  for ((i=0; ; i++)); do
    if sum=$(gh release view "$base" --json assets --jq ".assets[] | select(.name==\"$name.tar.gz\") | .digest") &&
       [[ $sum =~ ^sha256:[0-9a-f]{64}$ ]]; then break; fi
    [[ $1 == inflight ]] || { echo "::error::取不到 $name 的包摘要"; exit 1; }
    (( i < 20 )) || { echo "::notice::$name 尚未就绪，正式发布按实际基准验证"; exit 0; }
    sleep 30
  done
  # dev 已核过压缩包摘要并实跑包内程序。只有同一份压缩包才能沿用程序摘要。
  proof="$ARCH-$base-$commit-${sum#sha256:}"
  if [[ $1 == release ]] && digest=$(bash .github/scripts/release-proof.sh "$proof"); then
    echo "$ARCH=$base:$digest" >> "$GITHUB_OUTPUT"
    exit 0
  fi
  gh release download "$base" -p "$name.tar.gz" -D "$RUNNER_TEMP"
  echo "${sum#sha256:}  $RUNNER_TEMP/$name.tar.gz" | sha256sum -c -
  if [[ $1 == inflight ]]; then
    gh attestation verify "$RUNNER_TEMP/$name.tar.gz" --repo "$GITHUB_REPOSITORY" \
      --signer-workflow "$GITHUB_REPOSITORY/.github/workflows/release.yml" \
      --source-ref "refs/tags/$base" --source-digest "$commit" --deny-self-hosted-runners
  fi
  export ROLLBACK_CANDIDATE_BIN="$RUNNER_TEMP/candidate"
  tar xOzf "$RUNNER_TEMP/$name.tar.gz" "$name/bin/pandora" > "$ROLLBACK_CANDIDATE_BIN"
  chmod 0555 "$ROLLBACK_CANDIDATE_BIN"
  digest=$(sha256sum "$ROLLBACK_CANDIDATE_BIN" | cut -c1-64)
  proof="$proof-$digest"
fi
verdict="" from=""
for attempt in 1 2; do
  rc=0; out="$RUNNER_TEMP/rollback-compat.$attempt.log"
  ROLLBACK_COMPAT_OUT="$RUNNER_TEMP/rollback-compat.env" timeout 35m \
    bash .github/scripts/rollback-compat.sh ${base:+"$base"} 2>&1 | tee "$out" || rc=$?
  verdict="$(sed -n 's/^rollback-compat: \([a-z]*\) .*/\1/p' "$out" | tail -n 1)"
  # broken 与 registered 是确定的结论，重试不会变；出错、超时（没有结论行）才重试
  case "$verdict" in ok | skipped | broken | registered) break ;; esac
  echo "::warning::回滚兼容检查第 $attempt 次没有结论（退出码 $rc），重试"
done
[ ! -f "$RUNNER_TEMP/rollback-compat.env" ] || from="$(sed -n 's/^PANDORA_ROLLBACK_SWAP_FROM=//p' "$RUNNER_TEMP/rollback-compat.env")"
case "$verdict" in
  ok) [[ $rc == 0 && -n $digest && $from == "$base" ]]
      echo "proof=$proof" >> "$GITHUB_OUTPUT"
      echo "$ARCH=$from:$digest" >> "$GITHUB_OUTPUT" ;;
  skipped) [[ $rc == 0 && -z $base ]] ;;
  *) echo "::error::回滚兼容检查结论 ${verdict:-出错}：生产的程序跑不了这一版的库，回滚要退迁移。这一版不出包，拆成扩展再收缩（先加新的、保留旧的，下一版再删）"
     exit 1 ;;
esac
