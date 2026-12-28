import { useState } from 'react'
import { cn } from '@/lib/utils'
import { formatMoney } from '../../../core/format'
import { navigate } from '../../../core/router'
import { Empty, EmptyValue, QueryView, Skeleton } from '../../../ui'
import { Btn, Num } from '../../kit'
import { useBalance } from '../../queries'
import type { CustomerScreenProps } from '../index'
import { ListSkeleton, ListTitle, Month, MoreButton, ROW, RowContent } from '../orders/Parts'
import { GiftHistory, RedeemResult, RedeemSheet, type RedeemDone } from './Redeem'
import { ledgerByMonth, ledgerView } from './logic'
import { TopupSheet } from './Topup'

const HISTORY_PREVIEW = 8

export default function Wallet({ rest }: CustomerScreenProps) {
  const [topupOpen, setTopupOpen] = useState(false)
  const [done, setDone] = useState<RedeemDone | null>(null)

  if (rest[0] === 'redeem' && rest[1] === 'done' && done) return <RedeemResult info={done} />

  const redeemOpen = rest[0] === 'redeem'

  return (
    <div data-slot="wallet" className="space-y-8 text-foreground">
      <BalanceCard onTopup={() => setTopupOpen(true)} onRedeem={() => navigate('/wallet/redeem', { replace: true })} />
      <History />
      <GiftHistory />
      <TopupSheet open={topupOpen} onClose={() => setTopupOpen(false)} />
      <RedeemSheet
        open={redeemOpen}
        onClose={() => navigate('/wallet', { replace: true })}
        onDone={(r) => {
          setDone(r)
          navigate('/wallet/redeem/done', { replace: true })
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
          <Num key={balance.data.balance} className="inline-block animate-enter">
            {formatMoney(balance.data.balance)}
          </Num>
        ) : balance.isError ? (
          <EmptyValue />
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
              {ledgerByMonth(all ? d.history : d.history.slice(0, HISTORY_PREVIEW)).map((g) => (
                <Month key={g.key} label={g.label}>
                  {g.rows.map((h, i) => {
                    const v = ledgerView(h)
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
