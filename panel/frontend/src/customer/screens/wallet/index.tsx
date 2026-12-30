import { useEffect, useRef, useState } from 'react'
import { cn } from '@/lib/utils'
import { formatMoney } from '../../../core/format'
import { navigate } from '../../../core/router'
import { Empty, QueryView, Skeleton } from '../../../ui'
import { Btn, Num } from '../../kit'
import { useBalance, useSiteTimeZone } from '../../queries'
import type { CustomerScreenProps } from '../index'
import { ListSkeleton, ListTitle, Month, MoreButton, ROW, RowContent } from '../orders/Parts'
import { GiftHistory, RedeemResult, RedeemSheet, type RedeemDone } from './Redeem'
import { ledgerByMonth, ledgerView } from './logic'
import { TopupSheet } from './Topup'

const HISTORY_PREVIEW = 8

export default function Wallet({ rest }: CustomerScreenProps) {
  const [topupOpen, setTopupOpen] = useState(false)
  const [done, setDone] = useState<RedeemDone | null>(null)
  // 兑换弹层是不是从这页的「兑换卡」推进历史的：是的话关掉就退回这一条，「‹ 返回」与浏览器后退都落回 #/wallet
  const pushed = useRef(false)
  const redeemOpen = rest[0] === 'redeem'
  useEffect(() => {
    if (!redeemOpen) pushed.current = false
  }, [redeemOpen])

  if (redeemOpen && rest[1] === 'done' && done) return <RedeemResult info={done} />

  return (
    <div data-slot="wallet" className="space-y-8 text-foreground">
      <BalanceCard
        onTopup={() => setTopupOpen(true)}
        onRedeem={() => {
          pushed.current = true
          navigate('/wallet/redeem')
        }}
      />
      <History />
      <GiftHistory />
      <TopupSheet open={topupOpen} onClose={() => setTopupOpen(false)} />
      <RedeemSheet
        open={redeemOpen}
        onClose={() => (pushed.current ? window.history.back() : navigate('/wallet', { replace: true }))}
        onDone={(r) => {
          setDone(r)
          // 历史里要有一条 #/wallet 在完成页下面：外框的「‹ 返回」在有上一页时就是后退。
          // 从钱包点进来的已经有了，原地换成完成页；直接打开、从别的页链过来的先把这一条换成钱包，再推完成页
          if (!pushed.current) navigate('/wallet', { replace: true })
          navigate('/wallet/redeem/done', { replace: pushed.current })
        }}
      />
    </div>
  )
}

function BalanceCard({ onTopup, onRedeem }: { onTopup: () => void; onRedeem: () => void }) {
  const balance = useBalance()
  return (
    <section aria-label="账户余额" className="rounded-2xl border border-border bg-card p-5 sm:p-8">
      <div className="text-label text-muted-foreground">账户余额</div>
      <div className="mt-1 text-figure-lg tabular-nums">
        {balance.data ? (
          // 「¥」照 kit 的 BigNumber 用 24（text-title），数字 56；与邀请返利的可用佣金、充值弹层同一写法
          <span key={balance.data.balance} className="inline-flex animate-enter items-baseline gap-1">
            <span className="text-title">¥</span>
            <Num>{formatMoney(balance.data.balance).replace('¥', '')}</Num>
          </span>
        ) : balance.isError ? (
          // 读不出来不画「—」（像是真的余额）：说清楚并给重试，占的高度和金额一样
          <div role="alert" className="flex h-[1lh] items-center gap-1 text-body font-normal text-muted-foreground">
            余额没读出来，
            <Btn tone="text" size="sm" onClick={() => void balance.refetch()}>
              重试
            </Btn>
          </div>
        ) : (
          <Skeleton width={180} height="1lh" />
        )}
      </div>
      <div className="mt-6 flex gap-3">
        <Btn tone="hot" grow onClick={onTopup}>
          充值
        </Btn>
        <Btn tone="soft" grow onClick={onRedeem}>
          兑换卡
        </Btn>
      </div>
    </section>
  )
}

function History() {
  const balance = useBalance()
  const timeZone = useSiteTimeZone()
  const [all, setAll] = useState(false)
  return (
    <section aria-label="余额记录">
      <ListTitle>余额记录</ListTitle>
      {balance.isPending ? (
        <ListSkeleton rows={4} label="余额记录加载中" />
      ) : (
        <QueryView query={balance} isEmpty={(d) => d.history.length === 0} empty={<Empty bare title="还没有余额变动" />}>
          {(d) => (
            <div className="stagger-enter space-y-6">
              {ledgerByMonth(all ? d.history : d.history.slice(0, HISTORY_PREVIEW), timeZone).map((g) => (
                <Month key={g.key} label={g.label}>
                  {g.rows.map((h, i) => {
                    const v = ledgerView(h, timeZone)
                    return (
                      <div key={`${h.at}-${i}`} className={ROW}>
                        <RowContent icon={v.icon} title={v.title} sub={v.sub} amount={<span className={cn(!v.out && 'text-success')}>{v.amount}</span>} />
                      </div>
                    )
                  })}
                </Month>
              ))}
              {!all && d.history.length > HISTORY_PREVIEW && <MoreButton onClick={() => setAll(true)}>显示全部 {d.history.length} 条</MoreButton>}
            </div>
          )}
        </QueryView>
      )}
    </section>
  )
}
