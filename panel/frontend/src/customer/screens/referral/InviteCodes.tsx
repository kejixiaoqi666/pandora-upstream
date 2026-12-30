import { cn } from '@/lib/utils'
import { copyText } from '../../../core/clipboard'
import { failureText } from '../../../core/error-ref'
import { Tag, useToast } from '../../../ui'
import { Btn, Sheet } from '../../kit'
import { useSiteTimeZone } from '../../queries'
import { SHEET_END } from '../common/PayMethodPicker'
import { shortDate } from '../common/traffic'
import { LIST } from '../orders/Parts'
import { activeCodeCount, canCreateCode, codeStatusLabel, inviteLink } from './logic'
import { useCreateInviteCode, useInvite } from './queries'

/** 管理邀请码：每个码的状态、注册人数、访问量；在上限内可以再生成 */
export function InviteCodesSheet({ open, onClose }: { open: boolean; onClose: () => void }) {
  const toast = useToast()
  const { data } = useInvite()
  const timeZone = useSiteTimeZone()
  const create = useCreateInviteCode()
  if (!data) return null
  const canCreate = canCreateCode(data.codes, data.max_codes)

  async function copyLink(code: string) {
    if (await copyText(inviteLink(code, window.location.origin))) toast('邀请链接已复制')
    else toast('复制失败，请再试一次', 'danger')
  }

  function onCreate() {
    create.mutate(undefined, {
      onSuccess: () => toast('已生成新的邀请码'),
      onError: (e) => toast(failureText(e, '生成失败，请稍后重试'), 'danger'),
    })
  }

  return (
    <Sheet open={open} onClose={onClose} title="管理邀请码">
      <div data-slot="invite-codes" className={cn('flex flex-col gap-3 text-foreground', SHEET_END)}>
        <div className="text-label text-muted-foreground">
          有效 {activeCodeCount(data.codes)} 个，最多 {data.max_codes} 个
        </div>
        <ul className={LIST}>
          {data.codes.map((c) => {
            const active = c.status === 'active'
            return (
              <li key={c.code} className="flex items-center gap-3 px-4 py-3">
                <span className="min-w-0 flex-1">
                  <span className="flex flex-wrap items-center gap-2">
                    <span className={cn('text-body font-semibold tracking-wide', !active && 'text-muted-foreground')}>{c.code}</span>
                    <Tag tone={active ? 'ok' : 'neutral'}>{codeStatusLabel(c.status)}</Tag>
                  </span>
                  <span className="mt-1 block text-label text-muted-foreground tabular-nums">
                    注册 {c.invited} 人 · 访问 {c.visits} 次<span className="max-sm:hidden"> · {shortDate(c.created_at, timeZone)} 生成</span>
                  </span>
                </span>
                {active && (
                  <Btn tone="text" size="sm" className="-mr-2" aria-label={`复制 ${c.code} 的邀请链接`} onClick={() => void copyLink(c.code)}>
                    复制链接
                  </Btn>
                )}
              </li>
            )
          })}
        </ul>
        <Btn tone="soft" full busy={create.isPending} disabled={!canCreate} onClick={onCreate}>
          {canCreate ? '再生成一个' : `已有 ${data.max_codes} 个有效的，不能再生成`}
        </Btn>
      </div>
    </Sheet>
  )
}
