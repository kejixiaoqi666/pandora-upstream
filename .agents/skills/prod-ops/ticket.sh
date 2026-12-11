#!/usr/bin/env bash
# 只读看生产工单（prod-ops「看工单」）。以巡检账号跑，参数经 bash -s -- 传：
#   ssh prod-ro 'bash -s -- list [小时数]' < .agents/skills/prod-ops/ticket.sh          最近建的工单（缺省 24 小时，最多 50 张）
#   ssh prod-ro 'bash -s -- show <工单号|邮箱>' < .agents/skills/prod-ops/ticket.sh      一张工单：消息、图片清单、账号、订阅、最近订单
#   ssh prod-ro 'bash -s -- image <附件 id>' < .agents/skills/prod-ops/ticket.sh | base64 -d > .amp/in/orb-backup/tickets/<附件 id>.jpg
# 给邮箱时看这个账号最新的一张，另列它别的工单。以 root 跑（ssh prod）结果相同。
# 只读：库里巡检角色只有这里用到的列的 SELECT（configure-app-role.sql 第 10 节），连接带只读事务与 10 秒超时；
# 不回复、不关单、不改任何东西。邮箱打成掩码（前两位、后两位）；时间是北京时间。
# 参数只认工单号、邮箱、附件 id 的格式，校验过才拼进 SQL。
set -euo pipefail
export LC_ALL=C.UTF-8
die() { echo "ticket.sh: $*" >&2; exit 1; }
if [ "$(id -u)" = 0 ]; then
  pg_cmd=(/opt/pandora/deploy/psql.sh)
else
  pg_cmd=(psql -h /var/run/postgresql -p "$(pg_lsclusters --no-header 2>/dev/null | awk '$1 == 18 && $2 == "main" { print $3 }' || true)" -d pandora)
fi
pg() {
  PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s -c timezone=Asia/Shanghai' \
    "${pg_cmd[@]}" -X -q -tA -v ON_ERROR_STOP=1 -F $'\t' -c "$1"
}
mask="left(split_part(u.email::text, '@', 1), 2) || '***' || CASE WHEN length(split_part(u.email::text, '@', 1)) > 4
       THEN right(split_part(u.email::text, '@', 1), 2) ELSE '' END || '@' || split_part(u.email::text, '@', 2)"
ts() { printf "to_char(%s, 'MM-DD HH24:MI')" "$1"; }

case "${1:-}" in
  list)
    h="${2:-24}"
    [[ "$h" =~ ^[0-9]{1,4}$ ]] || die "小时数要是整数"
    pg "SELECT t.ticket_no, t.category, t.status, $(ts t.created_at),
               (SELECT count(*) FROM ticket_attachments a WHERE a.ticket_id = t.id) || ' 图', t.subject
          FROM tickets t WHERE t.created_at >= now() - interval '$h hours'
         ORDER BY t.created_at DESC LIMIT 50"
    ;;
  show)
    q="${2:-}"
    if [[ "$q" =~ ^TK[0-9]{8}-[A-Z2-7]{8}$ ]]; then
      where="t.ticket_no = '$q'"
    elif [[ "$q" =~ ^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+$ ]]; then
      where="t.id = (SELECT t2.id FROM tickets t2 JOIN users u2 ON u2.id = t2.user_id
                      WHERE u2.email = '$q' ORDER BY t2.created_at DESC LIMIT 1)"
    else
      die "show 要工单号（TK20261210-XXXXXXXX）或邮箱"
    fi
    tid="$(pg "SELECT t.id FROM tickets t WHERE $where")"
    [ -n "$tid" ] || die "没有这张工单"
    echo "== 工单"
    pg "SELECT format(E'%s  类别 %s  优先级 %s  状态 %s%s\n建单 %s  更新 %s  首次回复 %s%s\n标题：%s',
                      t.ticket_no, t.category, t.priority, t.status,
                      CASE WHEN t.closed_reason IS NOT NULL THEN '（' || t.closed_reason || coalesce('：' || t.closed_note, '') || '）' ELSE '' END,
                      $(ts t.created_at), $(ts t.updated_at), coalesce($(ts t.first_responded_at), '还没有'),
                      coalesce(E'\n关联订单 ' || t.related_order_no, ''), t.subject)
          FROM tickets t WHERE t.id = '$tid'"
    echo
    echo "== 消息（图片用 image <附件 id> 取；关单时图片随之删掉）"
    pg "SELECT format(E'--- %s %s%s\n%s%s', $(ts m.created_at),
                      CASE m.author_kind WHEN 'user' THEN '用户' WHEN 'agent' THEN '客服' ELSE '系统' END,
                      CASE WHEN r.withdrawn THEN '（已撤回）' WHEN r.message_id IS NOT NULL THEN '（改过，第 ' || r.version || ' 版）' ELSE '' END,
                      CASE WHEN coalesce(r.withdrawn, false) THEN '' ELSE coalesce(r.body, m.body) END,
                      coalesce((SELECT string_agg(format(E'\n[图] %s  %s %sx%s %s KB', a.id, a.mime, a.width, a.height, a.byte_size / 1024),
                                                  '' ORDER BY a.created_at)
                                  FROM ticket_attachments a WHERE a.message_id = m.id), ''))
          FROM ticket_messages m LEFT JOIN ticket_message_revisions r ON r.message_id = m.id
         WHERE m.ticket_id = '$tid' ORDER BY m.created_at, m.id"
    echo
    echo "== 账号"
    pg "SELECT format('%s  状态 %s  注册 %s  邮箱验证 %s  最近登录 %s%s', $mask, u.status, $(ts u.created_at),
                      CASE WHEN u.email_verified_at IS NULL THEN '否' ELSE '是' END, coalesce($(ts u.last_login_at), '-'),
                      CASE WHEN u.deleted_at IS NOT NULL THEN '  已注销' ELSE '' END)
          FROM tickets t JOIN users u ON u.id = t.user_id WHERE t.id = '$tid'"
    echo
    echo "== 这个账号的别的工单"
    pg "SELECT format('%s  %s  %s  %s  %s', o.ticket_no, o.category, o.status, $(ts o.created_at), o.subject)
          FROM tickets t JOIN tickets o ON o.user_id = t.user_id AND o.id <> t.id
         WHERE t.id = '$tid' ORDER BY o.created_at DESC LIMIT 10"
    echo
    echo "== 订阅"
    pg "SELECT format('%s  %s（%s%s）  状态 %s  %s → %s%s%s%s%s', s.id, p.name, p.kind,
                      CASE WHEN p.deleted_at IS NOT NULL THEN '，已删' WHEN p.status <> 'active' THEN '，' || p.status ELSE '' END,
                      s.status, $(ts s.current_period_start), coalesce($(ts s.current_period_end), '-'),
                      CASE WHEN s.permanent THEN '  永久' ELSE '' END,
                      CASE WHEN s.paused_at IS NOT NULL THEN '  暂停于 ' || $(ts s.paused_at) || '（' || coalesce(s.paused_by, '?') || '）' ELSE '' END,
                      CASE WHEN s.renewal_closed_at IS NOT NULL THEN '  停续于 ' || $(ts s.renewal_closed_at) ELSE '' END,
                      CASE WHEN NOT p.allow_renewal THEN '  套餐不许续费' ELSE '' END)
          FROM tickets t JOIN subscriptions s ON s.user_id = t.user_id JOIN plans p ON p.id = s.plan_id
         WHERE t.id = '$tid' ORDER BY s.created_at DESC LIMIT 20"
    echo
    echo "== 最近订单（10 张）"
    pg "SELECT format('%s  %s  %s  应付 %s 余额抵 %s 实付 %s  %s  建 %s%s%s%s', o.order_no, o.kind, o.status, o.payable_amount,
                      o.balance_applied, o.paid_amount, coalesce(o.channel, '-'), $(ts o.created_at),
                      coalesce('  付 ' || $(ts o.paid_at), ''), coalesce('  开通 ' || $(ts o.fulfilled_at), ''),
                      coalesce('  取消原因 ' || o.cancel_reason, ''))
          FROM tickets t JOIN orders o ON o.user_id = t.user_id
         WHERE t.id = '$tid' ORDER BY o.created_at DESC LIMIT 10"
    ;;
  image)
    id="${2:-}"
    [[ "$id" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] || die "image 要附件 id（show 里 [图] 后面那一串）"
    out="$(pg "SELECT encode(data, 'base64') FROM ticket_attachment_blobs WHERE attachment_id = '$id'")"
    [ -n "$out" ] || die "没有这张图（工单关了的图片已删）"
    printf '%s\n' "$out"
    ;;
  *) die "用法：list [小时数] | show <工单号|邮箱> | image <附件 id>" ;;
esac
