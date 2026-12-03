// 用户详情「邀请与佣金」页签（只读）：谁邀请了 TA、TA 邀请了谁、这个人拿到的佣金、提现与转入余额
import { useState } from 'react'
import { formatDateTime, formatMoney } from '../../../core/format'
import { href } from '../../../core/router'
import { withdrawMethodLabel } from '../../../core/withdraw-methods'
import { Empty, Pager, QueryView, StatStrip, Table } from '../../../ui'
import { KvList, KvRow, SectionTitle } from '../../kit'
import { INVITEES_PAGE, useUserCommission, useUserInvitees, type CommissionEntry, type UserCommission, type UserDetail } from './api'
import { USER_STATUS_VIEW, userLabel } from './model'
import { commissionStats, entryStateLabel, levelLabel, termsLabel, withdrawalLabel } from './referral'
import css from './Subs.module.css'

const userHref = (id: string) => href(`/users/list/${encodeURIComponent(id)}`)

export function ReferralTab({ d, now }: { d: UserDetail; now: Date }) {
  const commission = useUserCommission(d.id)
  return (
    <>
      <StatStrip label="邀请与佣金统计" count={7} items={commission.data ? commissionStats(commission.data.summary) : undefined} />
      <KvList boxed>
        <KvRow label="邀请人">
          {d.referrer ? <a href={userHref(d.referrer.id)}>{d.referrer.email}</a> : <span className={css.dim}>没有邀请人</span>}
        </KvRow>
        <KvRow label="佣金口径">
          {commission.data ? termsLabel(commission.data.summary) : <span className={css.dim}>读取中…</span>}
        </KvRow>
      </KvList>
      <InviteesSection d={d} />
      <QueryView query={commission} isEmpty={() => false} empty={null} rows={3}>
        {(c) => (
          <>
            <EntriesSection entries={c.entries} now={now} />
            <PayoutsSection c={c} />
          </>
        )}
      </QueryView>
    </>
  )
}

function InviteesSection({ d }: { d: UserDetail }) {
  const [offset, setOffset] = useState(0)
  const q = useUserInvitees(d.id, offset)
  return (
    <section>
      <SectionTitle hint="后台改过邀请人的，以最新一次为准">TA 邀请的人</SectionTitle>
      <QueryView
        query={q}
        rows={3}
        isEmpty={(p) => p.total === 0}
        empty={<Empty bare title="还没有邀请过人" description="别人用 TA 的邀请链接注册后，会列在这里。" />}
      >
        {(page) => (
          <Table
            boxed
            label="被邀请人"
            rowKey={(i) => i.id}
            rows={page.invitees}
            columns={[
              {
                key: 'who',
                header: '用户',
                render: (i) => <a href={userHref(i.id)}>{userLabel(i)}</a>,
              },
              {
                key: 'status',
                header: '状态',
                width: '84px',
                hideOnMobile: true,
                render: (i) => USER_STATUS_VIEW[i.status].label,
              },
              { key: 'created', header: '注册时间', width: '136px', hideOnMobile: true, render: (i) => <span className={`${css.dim} ${css.nowrap}`}>{formatDateTime(i.created_at)}</span> },
              { key: 'bound', header: '绑定时间', width: '136px', render: (i) => <span className={`${css.dim} ${css.nowrap}`}>{formatDateTime(i.bound_at)}</span> },
            ]}
            footer={
              page.total > INVITEES_PAGE ? (
                <Pager inline total={page.total} limit={INVITEES_PAGE} offset={offset} onChange={setOffset} />
              ) : (
                <span>共 {page.total} 位</span>
              )
            }
          />
        )}
      </QueryView>
    </section>
  )
}

function EntriesSection({ entries, now }: { entries: ReadonlyArray<CommissionEntry>; now: Date }) {
  return (
    <section>
      <SectionTitle hint="最近 100 条；点订单号看那张订单">佣金明细</SectionTitle>
      {entries.length === 0 ? (
        <Empty bare title="还没有佣金" description="TA 邀请的人付款后，按佣金设置计提，先冻结一段时间再变成可提现。" />
      ) : (
        <Table
          boxed
          label="佣金明细"
          rowKey={(e) => `${e.order_no}-${e.level}`}
          rows={entries}
          columns={[
            { key: 'time', header: '时间', width: '136px', hideOnMobile: true, render: (e) => <span className={`${css.dim} ${css.nowrap}`}>{formatDateTime(e.created_at)}</span> },
            {
              key: 'order',
              header: '订单',
              mono: true,
              render: (e) => (
                <>
                  <a className={css.nowrap} href={href(`/billing/orders?q=${encodeURIComponent(e.order_no)}`)}>
                    {e.order_no}
                  </a>
                  <span className={`${css.dim} ${css.nowrap} m-only`}>{formatDateTime(e.created_at)}</span>
                </>
              ),
            },
            { key: 'from', header: '来源', hideOnMobile: true, render: (e) => e.from || <span className={css.dim}>—</span> },
            { key: 'level', header: '级别', width: '130px', hideOnMobile: true, render: (e) => <span className={css.nowrap}>{levelLabel(e.level, e.share_percent)}</span> },
            { key: 'amount', header: '佣金', width: '90px', align: 'right', mono: true, render: (e) => <span className={css.nowrap}>{formatMoney(e.amount)}</span> },
            { key: 'state', header: '状态', width: '120px', render: (e) => <span className={css.nowrap}>{entryStateLabel(e, now)}</span> },
          ]}
          footer={<span>共 {entries.length} 条</span>}
        />
      )}
    </section>
  )
}

function PayoutsSection({ c }: { c: UserCommission }) {
  return (
    <section>
      <SectionTitle hint="提现是申请后由管理员审核打款；转入余额是用户自己把可提现佣金转进钱包">提现与转入余额</SectionTitle>
      {c.withdrawals.length === 0 && c.transfers.length === 0 ? (
        <Empty bare title="没有提现和转入余额" description="用户申请提现或把佣金转进余额后，会列在这里。" />
      ) : (
        <Table
          boxed
          label="提现与转入余额"
          rowKey={(r) => r.key}
          rows={[
            ...c.withdrawals.map((w) => ({ key: `w-${w.id}`, at: w.requested_at, what: `提现 · ${withdrawMethodLabel(w.method)}`, amount: w.amount, state: withdrawalLabel(w.status) + (w.reject_reason ? `（${w.reject_reason}）` : '') })),
            ...c.transfers.map((t) => ({ key: `t-${t.ledger_txn_id}`, at: t.created_at, what: '转入余额', amount: t.amount, state: '已完成' })),
          ].sort((a, b) => (a.at < b.at ? 1 : a.at > b.at ? -1 : 0))}
          columns={[
            { key: 'time', header: '时间', width: '136px', hideOnMobile: true, render: (r) => <span className={`${css.dim} ${css.nowrap}`}>{formatDateTime(r.at)}</span> },
            {
              key: 'what',
              header: '类型',
              render: (r) => (
                <>
                  {r.what}
                  <span className={`${css.dim} ${css.nowrap} m-only`}>{formatDateTime(r.at)}</span>
                </>
              ),
            },
            { key: 'amount', header: '金额', width: '100px', align: 'right', mono: true, render: (r) => <span className={css.nowrap}>{formatMoney(r.amount)}</span> },
            { key: 'state', header: '状态', width: '150px', render: (r) => <span className={css.nowrap}>{r.state}</span> },
          ]}
        />
      )}
    </section>
  )
}
