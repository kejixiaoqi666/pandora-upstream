import { useId, useState } from 'react'
import { cn } from '@/lib/utils'
import { ApiError } from '../../../core/api-error'
import { failureText } from '../../../core/error-ref'
import { formatMoney } from '../../../core/format'
import { isUSDTMethod, payoutAccountHint, withdrawMethodLabel } from '../../../core/withdraw-methods'
import { HoldButton, Input, useToast } from '../../../ui'
import { Btn, Num, Sheet } from '../../kit'
import type { Commission } from '../../queries'
import { useLastPayout, useRequestWithdrawal, useTransferCommission } from './queries'
import { endsIntent, useIntentKey } from '../common/intent'
import { SHEET_END } from '../common/PayMethodPicker'
import { parseWithdrawAmount, payoutError, payoutPrefill, withdrawBlock, yuanText } from './logic'
import type { LastPayout } from './schemas'

// ---------------------------------------------------------------------------
// 使用佣金的两个弹层：转入余额与申请提现用同一个可用额
// 幂等键：断网与 5xx 保留键（重试要拿回同一结果）；成功或 4xx 业务拒绝即动作结束、丢弃键
// ---------------------------------------------------------------------------

/** 转入余额：动钱、转了不能转回，确认键长按（design-spec-customer 第 9 节）；写明转了就不能提现；失败留在弹层里报错 */
export function TransferSheet({ open, onClose, summary }: { open: boolean; onClose: () => void; summary: Commission['summary'] }) {
  const toast = useToast()
  const transfer = useTransferCommission()
  const transferKey = useIntentKey()
  const [error, setError] = useState<string | null>(null)

  // 弹层关闭时清掉上一次的错误
  function close() {
    setError(null)
    onClose()
  }

  async function doTransfer() {
    const request = { amount: summary.available }
    try {
      await transfer.mutateAsync({ amount: summary.available, key: transferKey.keyFor(request) })
      transferKey.reset()
      toast(`已将 ${formatMoney(request.amount)} 转入余额`)
      close()
    } catch (e) {
      if (endsIntent(e)) transferKey.reset()
      setError(failureText(e, '转入失败，请稍后重试'))
      // 抛给长按按钮：退回初始状态，可以再按
      throw e
    }
  }

  return (
    <Sheet
      open={open}
      onClose={close}
      title="转入余额"
      dismissible={!transfer.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={close} disabled={transfer.isPending}>
            再想想
          </Btn>
          <HoldButton variant="primary" onConfirm={doTransfer} confirmAgainLabel="再点一次确认转入" doneLabel="已转入">
            按住转入余额
          </HoldButton>
        </>
      }
    >
      <div data-slot="commission-transfer" className="text-center text-foreground">
        <div className="flex items-baseline justify-center gap-1">
          <span className="text-title">¥</span>
          <Num className="text-figure-lg">{yuanText(summary.available)}</Num>
        </div>
        <p className="mt-2 text-label text-muted-foreground">马上到账，可以买套餐和续费；转入后不能再提现</p>
        {error && <ErrorText className="mt-2">{error}</ErrorText>}
      </div>
    </Sheet>
  )
}

/** 申请提现：金额（带「全部」）+ 方式 + 收款账号；按钮写明金额 */
export function WithdrawSheet({ open, onClose, summary }: { open: boolean; onClose: () => void; summary: Commission['summary'] }) {
  const withdraw = useRequestWithdrawal()
  // 幂等键留在外层：断网后关掉弹层再开，同样的申请还是同一个键
  const withdrawKey = useIntentKey()
  // 弹层开着时数据刷新成被锁的状态（有一笔在途、不足最低额、没有开放方式）：整块换成一句说明
  const block = withdrawBlock(summary)
  return (
    <Sheet open={open} onClose={onClose} title="申请提现" dismissible={!withdraw.isPending}>
      {block ? (
        <div data-slot="withdraw-blocked" className={cn('flex flex-col gap-6 text-center text-foreground', SHEET_END)}>
          <p className="text-body">{block}</p>
          <Btn tone="soft" full onClick={onClose}>
            知道了
          </Btn>
        </div>
      ) : (
        <WithdrawForm summary={summary} withdraw={withdraw} withdrawKey={withdrawKey} onDone={onClose} />
      )}
    </Sheet>
  )
}

function ErrorText({ children, className }: { children: string; className?: string }) {
  return (
    <p className={cn('text-label text-destructive', className)} role="alert">
      {children}
    </p>
  )
}

/** 弹层打开才挂上：每次打开都重新取上一次的账号，关掉就清空填过的内容 */
function WithdrawForm({ summary, withdraw, withdrawKey, onDone }: {
  summary: Commission['summary']
  withdraw: ReturnType<typeof useRequestWithdrawal>
  withdrawKey: ReturnType<typeof useIntentKey>
  onDone: () => void
}) {
  const toast = useToast()
  const noteId = useId()
  // 预填上一次申请用的方式与账号，预填后可改（xiaobai 12-24 定）。只认第一次取到的：
  // 填到一半后台又刷新出别的账号时，框里的内容不能自己变
  const fetched = useLastPayout().data
  const [last, setLast] = useState<LastPayout | null>(null)
  if (!last && fetched) setLast(fetched)
  // null = 用户还没动过，跟着预填走
  const [pickedMethod, setMethod] = useState<string | null>(null)
  const [typed, setTyped] = useState<LastPayout | null>(null)
  const [amount, setAmount] = useState('')
  const [errors, setErrors] = useState<{ amount?: string; method?: string; payout?: string; form?: string }>({})

  const { method: activeMethod, payout } = payoutPrefill(summary.withdraw_methods, last, pickedMethod, typed)

  // 账号下面这一行一直占着（没话说时是空的）：换方式、预填晚到、报错都只换字，提交按钮不挪位
  const prefilled = payout !== '' && typed?.method !== activeMethod
  const accountHint = isUSDTMethod(activeMethod) ? (
    <span className="text-warn">{prefilled ? '上次用的地址，核对是哪条链再提交' : '链和地址要一致，填错追不回来'}</span>
  ) : prefilled ? (
    '上次提现用的账号，要换直接改'
  ) : (
    '\u00a0'
  )

  // 换了方式就不留原来的账号：支付宝账号不能当成 USDT 地址交上去
  function pickMethod(m: string) {
    // 点的就是现在这种也算选定：上次的方式这时才取回来，不能把它换掉
    setMethod(m)
    if (m === activeMethod) return
    setTyped(null)
    setErrors((e) => ({ ...e, method: undefined, payout: undefined }))
  }

  // 按钮上写明金额；没填或填错时不算
  const parsed = parseWithdrawAmount(amount, { min: summary.min_withdraw, available: summary.available })
  const cents = 'cents' in parsed ? parsed.cents : null

  function submitWithdraw() {
    if (withdraw.isPending) return
    const checked = parseWithdrawAmount(amount, { min: summary.min_withdraw, available: summary.available })
    const detail = payout.trim()
    const payoutErr = payoutError(activeMethod, payout)
    const next = {
      amount: 'error' in checked ? checked.error : undefined,
      payout: payoutErr,
    }
    setErrors(next)
    if ('error' in checked || payoutErr) return
    const body = { amount: checked.cents, method: activeMethod, payout_detail: detail }
    withdraw.mutate(
      { body, key: withdrawKey.keyFor(body) },
      {
        onSuccess: () => {
          withdrawKey.reset()
          toast('提现申请已提交，等待审核')
          onDone()
        },
        onError: (e) => {
          if (endsIntent(e)) withdrawKey.reset()
          const apiErr = e instanceof ApiError ? e : undefined
          const methodErr = apiErr?.fields?.method
          const payoutFieldMsg = apiErr?.fields?.payout_detail
          if (methodErr || payoutFieldMsg) {
            setErrors({ method: methodErr, payout: payoutFieldMsg })
          } else {
            setErrors({ form: failureText(e, '提交失败，请稍后重试') })
          }
        },
      },
    )
  }

  return (
    // 表单：在金额或账号框里按回车等于点「申请提现」，没满最低额时同样提示
    <form
      data-slot="withdraw"
      noValidate
      className={cn('flex flex-col gap-5 text-foreground', SHEET_END)}
      onSubmit={(e) => {
        e.preventDefault()
        submitWithdraw()
      }}
    >
      <div className="text-center">
        {/* 直接在大数字上填；底下的线一直在，看得出能填 */}
        <label className="inline-flex items-baseline gap-1 border-b-2 border-border-strong transition-colors focus-within:border-primary">
          <span aria-hidden="true" className="text-title">
            ¥
          </span>
          <input
            inputMode="decimal"
            autoComplete="off"
            maxLength={10}
            placeholder="0"
            aria-label="提现金额（元）"
            aria-invalid={errors.amount !== undefined || undefined}
            aria-describedby={noteId}
            className="border-0 bg-transparent p-0 text-center text-figure-lg text-foreground tabular-nums outline-none placeholder:text-muted-foreground"
            // 小数点比数字窄，少算半格，「¥」才贴着数字
            style={{ width: `${Math.max(amount.length - (amount.includes('.') ? 0.5 : 0), 1.5)}ch` }}
            value={amount}
            onChange={(e) => {
              setAmount(e.target.value.replace(/[^\d.]/g, ''))
              setErrors((old) => ({ ...old, amount: undefined }))
            }}
          />
        </label>
        <p id={noteId} role={errors.amount ? 'alert' : undefined} className={cn('mt-2 text-label', errors.amount ? 'text-destructive' : 'text-muted-foreground')}>
          {errors.amount ?? `最低 ${formatMoney(summary.min_withdraw)}，审核通过后打款`}
        </p>
        <Btn
          tone="text"
          size="sm"
          onClick={() => {
            setAmount(yuanText(summary.available).replaceAll(',', ''))
            setErrors((old) => ({ ...old, amount: undefined }))
          }}
        >
          全部提现 {formatMoney(summary.available)}
        </Btn>
      </div>
      <div>
        <div className="mb-2 text-label text-muted-foreground">收到哪里</div>
        {summary.withdraw_methods.length > 1 ? (
          <div className="flex flex-wrap gap-2" role="radiogroup" aria-label="收到哪里">
            {summary.withdraw_methods.map((m) => (
              <button
                key={m}
                type="button"
                role="radio"
                aria-checked={m === activeMethod}
                className={cn(
                  'h-11 flex-auto cursor-pointer rounded-xl border bg-card px-3 text-label font-medium text-foreground outline-none transition-colors focus-visible:ring-3 focus-visible:ring-ring/50',
                  m === activeMethod ? 'border-primary ring-1 ring-primary' : 'border-border hover:border-border-strong',
                )}
                onClick={() => pickMethod(m)}
              >
                {withdrawMethodLabel(m)}
              </button>
            ))}
          </div>
        ) : (
          <p className="text-body font-semibold">{withdrawMethodLabel(activeMethod)}</p>
        )}
        {errors.method && <ErrorText className="mt-2">{errors.method}</ErrorText>}
      </div>
      <Input
        label="收款账号"
        mono={isUSDTMethod(activeMethod)}
        placeholder={payoutAccountHint(activeMethod)}
        maxLength={200}
        autoComplete="off"
        value={payout}
        error={errors.payout}
        hint={accountHint}
        onChange={(e) => {
          // 动手填了就把方式也定住，理由同 pickMethod
          setMethod(activeMethod)
          setTyped({ method: activeMethod, payout_detail: e.target.value })
        }}
      />
      {errors.form && <ErrorText>{errors.form}</ErrorText>}
      <Btn type="submit" tone="hot" full busy={withdraw.isPending}>
        申请提现{cents !== null && <> <Num>{formatMoney(cents)}</Num></>}
      </Btn>
    </form>
  )
}
