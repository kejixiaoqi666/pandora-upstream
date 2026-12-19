#!/usr/bin/env bash
# 从固定命令收一份签名回执。每次重读，远端附注标签是唯一的消费记录。
set -euo pipefail
umask 077
tmp=$(mktemp -d); trap 'rm -rf -- "$tmp"' EXIT
printf 'panel %s\n' "${PANEL_CLAIM_PUB:?}" >"$tmp/claims"
printf 'result %s\n' "${PANEL_RESULT_PUB:?}" >"$tmp/results"
IFS= read -r message
cat >"$tmp/sig"
ssh-keygen -Y verify -f "$tmp/results" -I result -n pandora-result -s "$tmp/sig" <<<"$message"
read -r protocol repo from v sha oid unit stage status extra actual <<<"$message"
[[ $repo == shiheishan/pandora ]]
body=''
if [[ $protocol == panel-result-v2 ]]; then
  [[ $stage:$status == ok:ok && $extra =~ ^first_ready=[0-9]{10}$ ]]
  body=$'\n\n'"$extra"
else
  [[ $protocol == panel-result-v1 && -z $extra && -z $actual ]]
fi
[[ $v =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && $from =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
[[ $sha =~ ^[a-f0-9]{40}$ && $oid =~ ^[a-f0-9]{40}$ && $unit =~ ^pandora-upgrade-[0-9]{8}T[0-9]{6}Z$ ]]
case $stage:$status in
  ok:ok) tag=prod/$v ;;
  failed:rolled-back|monitor:rolled-back|failed:failed) tag=prod-failed/$v ;;
  *) exit 1 ;;
esac
claim=prod-claim/$v-1
# 独立命名空间，推送失败留下的本地标签不算回执。
git fetch -q --no-tags origin '+refs/tags/*:refs/receipt/*' '+refs/heads/main:refs/remotes/origin/main'
ref=refs/receipt/$claim
[[ $(git rev-parse --verify "$ref") == "$oid" ]]
git -c gpg.program=/bin/false -c gpg.x509.program=/bin/false -c gpg.ssh.allowedSignersFile="$tmp/claims" verify-tag "$ref"
subject=$(git for-each-ref --format='%(contents:subject)' "$ref")
[[ $subject == "panel-pull-v1 shiheishan/pandora $from $v $sha amd64 "* ]]
if [[ -n $actual ]]; then
  [[ $subject == *' web '* && $actual =~ ^actual=v[0-9]+\.[0-9]+\.[0-9]+$ ]]
  prior=refs/receipt/prod/$from
  git rev-parse --verify "$prior^{commit}" >/dev/null
  expected=$(git for-each-ref --format='%(contents:body)' "$prior" | sed -n '/^actual=/p')
  [[ $actual == "${expected:-actual=$from}" ]]
  body+=$'\n'"$actual"
fi
for t in "$claim" "$v"; do
  [[ $(git rev-parse --verify "refs/receipt/$t^{commit}") == "$sha" ]]
done
# 签名认领就是交接记录，prod-start/ 之后不再推（发版流水线合并，2026-12-19）；还有的必须指向同一提交
if git rev-parse -q --verify "refs/receipt/prod-start/$v" >/dev/null; then
  [[ $(git rev-parse --verify "refs/receipt/prod-start/$v^{commit}") == "$sha" ]]
fi
git merge-base --is-ancestor "$sha" origin/main
if git show-ref --verify --quiet "refs/receipt/$tag"; then
  [[ $(git rev-parse "refs/receipt/$tag^{commit}") == "$sha" ]]
  echo "$tag 已收件"; exit 0
fi
[[ -z $(git for-each-ref "refs/receipt/prod-guard/$v" "refs/receipt/prod-failed/$v") ]]
if git show-ref --verify --quiet "refs/receipt/prod/$v"; then
  # 下一版已认领时仍允许原单元的监控回滚纠正成功记录。
  [[ $(git rev-parse "refs/receipt/prod/$v^{commit}") == "$sha" ]]
  [[ $stage == monitor && $(git for-each-ref --format='%(contents:subject)' "refs/receipt/prod/$v") == "面板回执 $oid $unit ok" ]]
else
  [[ $(git for-each-ref --sort=-v:refname --count=1 --format='%(refname)' refs/receipt/prod-claim/) == "$ref" ]]
fi
object=$(printf 'object %s\ntype commit\ntag %s\ntagger %s\n\n面板回执 %s %s %s%s\n' \
  "$sha" "$tag" "$(git var GIT_COMMITTER_IDENT)" "$oid" "$unit" "$status" "$body" | git mktag)
git push --no-follow-tags origin "$object:refs/tags/$tag"
if [[ $status == ok && -n ${GITHUB_OUTPUT:-} ]]; then
  echo 'wake=true' >>"$GITHUB_OUTPUT"
fi
