// 《安全使用协议》页：登录后还没同意过（GET v1/me 的 terms_accepted_at 是 null）时挡在外框前，
// 点「同意」记进服务端（POST v1/me/terms）后进外框，之后不再出现；不同意只能退出登录。
import { useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import type { z } from 'zod'
import { noContent } from '../core/api'
import { signOut, useRuntime } from '../shell/runtime'
import { FormError, LinkButton, useLeaveSignal } from './auth-ui'
import { Btn } from './kit/Btn'
import { meSchema } from './queries'
import { SiteBrand } from './SiteBrand'

const RULES = [
  '禁止恶意共享、倒卖、公开订阅链接（可朋友之间轻度共享）',
  '禁止用于攻击、破解、扫描、爬虫等高危行为操作',
  '禁止违规获取、测绘、泄露节点服务器信息',
  '禁止恶意举报或故意导致节点失效',
  '禁止群发垃圾邮件、刷量、批量注册',
  '禁止用于诈骗、钓鱼、盗号、洗钱等违法行为',
  '禁止传播病毒木马、儿童色情、暴恐等违法内容',
  '禁止长时间恶意占满带宽，影响他人使用',
  '请保管好账号和订阅链接，发现泄露请及时重置或联系客服',
  '请遵守所在地法律法规，违规使用的后果由本人承担',
]

/** userId 是协议页给谁看的：同意只记给这个账号 */
export function TermsGate({ userId }: { userId: string }) {
  const runtime = useRuntime()
  const queryClient = useQueryClient()
  const leaveSignal = useLeaveSignal()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const accept = async () => {
    setBusy(true)
    setError(null)
    // 页面换走（别的标签页退出登录）就取消：401 后的重放会用当时的令牌，不能落到换上来的另一个账号身上
    const signal = leaveSignal()
    try {
      await runtime.api.post('v1/me/terms', noContent, { signal })
      // 直接改缓存进外框，不等再取一次 v1/me；缓存已换成别人的就不动
      queryClient.setQueryData<z.output<typeof meSchema>>(['customer', 'me'], (me) =>
        me?.user_id === userId ? { ...me, terms_accepted_at: new Date().toISOString() } : me,
      )
    } catch {
      if (signal.aborted) return
      setError('提交失败，请稍后重试')
      setBusy(false)
    }
  }

  return (
    <div data-slot="terms" className="min-h-screen bg-background px-4">
      <div className="mx-auto flex min-h-screen max-w-140 flex-col pt-10 pb-6 sm:pt-[7vh] sm:pb-8">
        <div className="mb-6 text-center">
          <SiteBrand size={30} />
        </div>
        <section aria-labelledby="terms-title" className="rounded-3xl bg-card p-5 pb-6 shadow-(--lift) sm:p-7">
          <h1 id="terms-title" className="text-heading">
            安全使用协议
          </h1>
          <p className="mt-1 text-label text-muted-foreground">开始使用前，请阅读并同意以下协议。</p>
          <ol className="mt-5 flex list-decimal flex-col gap-2 pl-6 text-body marker:text-muted-foreground">
            {RULES.map((rule) => (
              <li key={rule}>{rule}</li>
            ))}
          </ol>
          <div className="mt-5 flex flex-col gap-1 rounded-xl bg-sunken px-4 py-3 text-label text-muted-foreground">
            <p>为保障安全，系统会保留必要的连接和订阅记录，用于排查滥用。</p>
            <p>发现违规，将视情节提醒、限速、重置链接或封禁账号，严重违规不予退款。</p>
            <p>购买或使用即表示已阅读并同意以上协议。</p>
          </div>
          <div className="mt-6">
            <Btn full busy={busy} onClick={() => void accept()}>
              我已阅读并同意
            </Btn>
            <FormError>{error}</FormError>
          </div>
          <div className="mt-4 flex justify-center">
            {/* 提交中不能退出：免得这次同意晚到、记到接着登录的另一个账号上 */}
            <LinkButton onClick={() => { if (!busy) void signOut(runtime) }}>不同意，退出登录</LinkButton>
          </div>
        </section>
      </div>
    </div>
  )
}
