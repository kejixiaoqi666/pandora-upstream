import { useState } from 'react'
import { Segmented } from '@/components/ui/segmented'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { cn } from '@/lib/utils'
import { copyText } from '../../../core/clipboard'
import { formatMoney } from '../../../core/format'
import { navigate, useHashLocation } from '../../../core/router'
import { Empty, QueryView, Tag, Truncate, useToast } from '../../../ui'
import { Btn, Num } from '../../kit'
import { useCommission, useSiteConfig, useSiteTimeZone } from '../../queries'
import { LoadError } from '../common/Blocks'
import { shortDate } from '../common/traffic'
import { ListSkeleton, Month, MoreButton, ROW, RowContent } from '../orders/Parts'
import { ledgerByMonth } from '../wallet/logic'
import { InviteCodesSheet } from './InviteCodes'
import {
  commissionRecords,
  headline,
  inviteLink,
  inviteUsage,
  withdrawBlock,
  withdrawClosedHere,
  withdrawClosedHint,
  yuanText,
  type CommissionRecord,
} from './logic'
import { useInvite } from './queries'
import { TransferSheet, WithdrawSheet } from './UseSheets'

// 邀请返利（#/referral）：上面发链接，中间是能用的佣金（这一页唯一的大数字），下面是记录。
// 邀请码的状态、访问量和「再生成一个」不常用，收在「管理邀请码」里。

const PREVIEW = 8

export default function Referral() {
  const { query } = useHashLocation()
  const tab = query.get('tab') === 'friends' ? 'friends' : 'records'
  const invitees = useCommission().data?.summary.invitees
  return (
    <div data-slot="referral" className="text-foreground">
      <InviteCard />
      <CommissionCard />
      <Segmented
        label="记录"
        className="mt-8 mb-4 w-full sm:w-auto"
        value={tab}
        onChange={(next) => navigate('/referral', { query: { tab: next === 'friends' ? next : '' }, replace: true })}
        options={[
          { value: 'records', label: '佣金记录' },
          { value: 'friends', label: <>邀请的好友{invitees ? ` ${invitees}` : ''}</> },
        ]}
      />
      {tab === 'records' ? <Records key="records" /> : <Friends key="friends" />}
    </div>
  )
}

const CARD = 'rounded-2xl border border-border bg-card p-4 sm:p-6'

// ---------------------------------------------------------------------------
// 邀请卡：一句能拿多少，一条链接带复制，邀请码在下面一行
// ---------------------------------------------------------------------------
function InviteCard() {
  const toast = useToast()
  const invite = useInvite()
  const commission = useCommission()
  const closed = useSiteConfig().data?.registration_mode === 'closed'
  const [managing, setManaging] = useState(false)

  if (invite.isError) {
    return (
      <section className={CARD} aria-label="我的邀请链接">
        <LoadError error={invite.error} what="邀请链接" onRetry={() => void invite.refetch()} />
      </section>
    )
  }
  if (!invite.data || commission.isPending) {
    return (
      <SkeletonOf label="邀请链接加载中">
        <InviteView title="好友每次付款，你拿 20%" sub={SUB} code="ABCDEFGH" />
      </SkeletonOf>
    )
  }

  const summary = commission.data?.summary
  const usage = inviteUsage(invite.data)
  const { code } = invite.data.invite

  async function copy(text: string, what: string) {
    if (await copyText(text)) toast(`${what}已复制`)
    else toast('复制失败，请手动选中复制', 'danger')
  }

  return (
    <>
      <InviteView
        title={headline(summary)}
        sub={summary && summary.direct_rate_bp > 0 ? SUB : undefined}
        code={code}
        note={closed ? '站点暂停注册，邀请链接暂时无法使用。' : usage?.text}
        warn={closed || usage?.exhausted}
        onCopyLink={() => void copy(inviteLink(code, window.location.origin), '邀请链接')}
        onCopyCode={() => void copy(code, '邀请码')}
        onManage={() => setManaging(true)}
      />
      <InviteCodesSheet open={managing} onClose={() => setManaging(false)} />
    </>
  )
}

const SUB = '对方用你的链接注册就算，付款后佣金记到这里'

function InviteView({ title, sub, code, note, warn, onCopyLink, onCopyCode, onManage }: {
  title: string
  sub?: string
  code: string
  note?: string
  warn?: boolean
  onCopyLink?: () => void
  onCopyCode?: () => void
  onManage?: () => void
}) {
  const link = inviteLink(code, window.location.origin)
  return (
    <section className={CARD} aria-label="我的邀请链接">
      <h2 className="text-heading">{title}</h2>
      {sub && <p className="mt-1 text-label text-muted-foreground">{sub}</p>}
      <div className="mt-4 flex items-center gap-2 rounded-xl border border-border bg-sunken p-1.5 pl-4">
        <code className="min-w-0 flex-1 font-sans text-body">
          <Truncate text={link.replace(/^https?:\/\//, '')} />
        </code>
        <Btn tone="hot" className="px-4!" onClick={onCopyLink}>
          复制链接
        </Btn>
      </div>
      <div className="mt-2 flex flex-wrap items-center justify-between gap-x-4">
        <div className="flex items-center gap-2 text-label">
          <span className="text-muted-foreground">邀请码</span>
          <span className="font-semibold tracking-wide">{code}</span>
          <Btn tone="text" size="sm" aria-label="复制邀请码" onClick={onCopyCode}>
            复制
          </Btn>
        </div>
        <Btn tone="text" size="sm" className="-mr-2" onClick={onManage}>
          管理邀请码
        </Btn>
      </div>
      {note && <p className={cn('mt-2 text-label', warn ? 'text-warn' : 'text-muted-foreground')}>{note}</p>}
    </section>
  )
}

// ---------------------------------------------------------------------------
// 佣金卡：可用佣金是大数字，冻结与累计一行小字；两个去处同样重
// ---------------------------------------------------------------------------
function CommissionCard() {
  const commission = useCommission()
  const [sheet, setSheet] = useState<'transfer' | 'withdraw' | null>(null)

  if (commission.isError) {
    return (
      <section className={cn(CARD, 'mt-3')} aria-label="可用佣金">
        <LoadError error={commission.error} what="佣金概况" onRetry={() => void commission.refetch()} />
      </section>
    )
  }
  if (!commission.data) {
    return (
      <SkeletonOf label="可用佣金加载中" className="mt-3">
        <CommissionView available={10000} pending={1000} earned={10000} canTransfer canWithdraw />
      </SkeletonOf>
    )
  }

  const { summary } = commission.data
  const closed = withdrawClosedHere(summary)
  const block = withdrawBlock(summary)
  return (
    <>
      <CommissionView
        className="mt-3"
        available={summary.available}
        pending={summary.pending}
        earned={summary.total_earned}
        note={closed ? withdrawClosedHint(summary) : block}
        canTransfer={summary.available > 0}
        canWithdraw={closed ? null : block === null}
        onTransfer={() => setSheet('transfer')}
        onWithdraw={() => setSheet('withdraw')}
      />
      <TransferSheet open={sheet === 'transfer'} onClose={() => setSheet(null)} summary={summary} />
      <WithdrawSheet open={sheet === 'withdraw'} onClose={() => setSheet(null)} summary={summary} />
    </>
  )
}

function CommissionView({ available, pending, earned, note, canTransfer, canWithdraw, onTransfer, onWithdraw, className }: {
  /** 金额都是整数分 */
  available: number
  pending: number
  earned: number
  note?: string | null
  canTransfer: boolean
  /** null：提现关着，不画「申请提现」 */
  canWithdraw: boolean | null
  onTransfer?: () => void
  onWithdraw?: () => void
  className?: string
}) {
  return (
    <section className={cn(CARD, className)} aria-label="可用佣金">
      <div className="text-label text-muted-foreground">可用佣金</div>
      <div className="mt-1 flex items-baseline gap-1">
        <span className="text-title">¥</span>
        <Num key={available} className="inline-block animate-enter text-figure-lg">
          {yuanText(available)}
        </Num>
      </div>
      {earned > 0 && (
        <p className="mt-1 text-label text-muted-foreground tabular-nums">
          {pending > 0 && `另有 ${formatMoney(pending)} 冻结中 · `}累计 {formatMoney(earned)}
        </p>
      )}
      <div className="mt-5 flex gap-3">
        {canWithdraw !== null && (
          <Btn tone="soft" grow disabled={!canWithdraw} onClick={onWithdraw}>
            申请提现
          </Btn>
        )}
        <Btn tone="soft" grow disabled={!canTransfer} onClick={onTransfer}>
          转入余额
        </Btn>
      </div>
      {note && <p className="mt-3 text-label text-muted-foreground">{note}</p>}
    </section>
  )
}

// ---------------------------------------------------------------------------
// 佣金记录：三类记录合并倒序、按月分组，和钱包的余额记录同一种行
// ---------------------------------------------------------------------------
function Records() {
  const timeZone = useSiteTimeZone()
  const commission = useCommission((c) => commissionRecords(c, new Date(), timeZone))
  const [all, setAll] = useState(false)
  if (commission.isPending) return <ListSkeleton rows={4} label="佣金记录加载中" />
  return (
    <QueryView query={commission} empty={<Empty title="还没有佣金记录" description="好友通过你的链接注册并付款后，佣金会记在这里。" />}>
      {(rows) => (
        <div className="stagger-enter space-y-6">
          {ledgerByMonth(all ? rows : rows.slice(0, PREVIEW), timeZone).map((g) => (
            <Month key={g.key} label={g.label}>
              {g.rows.map((r) => (
                <RecordRow key={r.key} record={r} />
              ))}
            </Month>
          ))}
          {!all && rows.length > PREVIEW && <MoreButton onClick={() => setAll(true)}>显示全部 {rows.length} 条</MoreButton>}
        </div>
      )}
    </QueryView>
  )
}

function RecordRow({ record: r }: { record: CommissionRecord }) {
  const voided = r.tone === 'void'
  return (
    <div>
      <div className={ROW}>
        <RowContent
          icon={r.icon}
          title={r.title}
          sub={[r.ref, r.meta].filter(Boolean).join(' · ')}
          muted={voided}
          amount={
            <span className={cn(voided && 'line-through', r.tone === 'plus' && 'text-success')}>
              {r.amount > 0 ? '+' : '−'}
              {formatMoney(Math.abs(r.amount))}
            </span>
          }
          tag={r.tag && <Tag tone={r.tag}>{r.status}</Tag>}
        />
      </div>
      {r.txHash && <TxHash hash={r.txHash} url={r.txUrl} />}
    </div>
  )
}

/** USDT 已打款的链上交易哈希：和上面那行的文字对齐 */
function TxHash({ hash, url }: { hash: string; url?: string }) {
  const toast = useToast()
  async function copy() {
    if (await copyText(hash)) toast('交易哈希已复制')
    // 页面上只有缩写，选不到全文：有浏览器链接时引导去那里看完整哈希
    else toast(url ? '复制失败，可以点「在区块浏览器查看」看完整哈希' : '复制失败，请再试一次', 'danger')
  }
  return (
    <div className="-mt-1 flex flex-wrap items-center gap-x-1 pr-4 pb-2 pl-16 text-label text-muted-foreground">
      <span>
        交易哈希 <Truncate text={hash.trim()} middle mono />
      </span>
      <Btn tone="text" size="sm" aria-label="复制交易哈希" onClick={() => void copy()}>
        复制
      </Btn>
      {url && (
        <Btn tone="text" size="sm" href={url} target="_blank" rel="noopener noreferrer" aria-label="在区块浏览器查看（新窗口打开）">
          在区块浏览器查看
        </Btn>
      )}
    </div>
  )
}

// ---------------------------------------------------------------------------
// 邀请的好友：打码邮箱与注册日期；risk_flag 是风控内部判定，不给邀请人看
// ---------------------------------------------------------------------------
function Friends() {
  const invite = useInvite()
  const summary = useCommission().data?.summary
  const timeZone = useSiteTimeZone()
  const [all, setAll] = useState(false)
  if (invite.isPending) return <ListSkeleton rows={3} label="邀请的好友加载中" />
  return (
    <QueryView query={invite} isEmpty={(d) => d.invitees.length === 0} empty={<Empty title="还没有好友通过你的链接注册" description="把上面的链接发给朋友，对方注册后会出现在这里。" />}>
      {({ invitees }) => (
        <div className="stagger-enter space-y-6">
          <Month label={summary ? `${summary.invitees} 人注册，${summary.paid_invitees} 人付过款` : '通过你的链接注册'}>
            {(all ? invitees : invitees.slice(0, PREVIEW)).map((p, i) => (
              <div key={`${p.bound_at}-${i}`} className={ROW}>
                <RowContent icon="user" title={p.email} sub={`${shortDate(p.bound_at, timeZone)} 注册`} />
              </div>
            ))}
          </Month>
          {!all && invitees.length > PREVIEW && <MoreButton onClick={() => setAll(true)}>显示全部 {invitees.length} 人</MoreButton>}
        </div>
      )}
    </QueryView>
  )
}
