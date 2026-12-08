import { useToast } from '../../../ui'
import { Btn } from '../../kit'
import type { Subscription } from '../common/subscriptions'
import css from './Copy.module.css'
import { pausedNote } from './logic'
import { useResume } from './queries'

/** 订阅链接暂停时的提示（12-08）：长期未用的自己点恢复；分销商、后台停的只说找谁恢复 */
export function PausedNote({ sub }: { sub: Subscription }) {
  const toast = useToast()
  const resume = useResume()
  const note = pausedNote(sub)
  if (!note) return null
  return (
    <div className={css.paused} role="status">
      <p>{note.text}</p>
      {note.selfResume && (
        <Btn
          tone="primary"
          size="sm"
          busy={resume.isPending}
          onClick={() =>
            resume.mutate(sub.id, {
              onSuccess: () => toast('已恢复，在 App 里更新一次订阅就能用'),
              onError: () => toast('恢复失败，请稍后再试', 'danger'),
            })
          }
        >
          恢复使用
        </Btn>
      )}
    </div>
  )
}
