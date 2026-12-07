import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, Card, Empty, HoldButton, Modal, QueryView, Switch, Tag, TextArea, useToast } from '../../../ui'
import { switchBody, switchViews, validateSwitchReason, type SwitchView } from './switches'
import { useFailure, useInvalidateSecurity, useSwitches } from './queries'
import { switchSaved } from './schemas'
import css from './security.module.css'

export function SwitchesTab() {
  const switches = useSwitches()
  const [target, setTarget] = useState<SwitchView | null>(null)

  return (
    <div className={css.stack}>
      <QueryView query={switches} rows={6} isEmpty={(rows) => rows.length === 0} empty={<Empty title="没有降级开关" />}>
        {(rows) => {
          const views = switchViews(rows)
          return (
            <Card flush>
              {views.map((v) => (
                <SwitchLine key={v.code} view={v} onToggle={() => setTarget(v)} />
              ))}
            </Card>
          )
        }}
      </QueryView>
      {target && <ToggleModal view={target} onClose={() => setTarget(null)} />}
    </div>
  )
}

function SwitchLine({ view: v, onToggle }: { view: SwitchView; onToggle: () => void }) {
  const toggleable = v.kind === 'toggle'
  const paused = v.degraded && v.kind === 'toggle'
  return (
    <div className={css.swt}>
      <div className={css.swtMain}>
        <div className="tag-end">
          <span className={css.swtName}>{v.title}</span>
          <span title={v.kind === 'missing' ? `库里没有这一行，按${v.degraded ? '已暂停' : '未暂停'}处理，不能切换` : undefined}>
            {v.kind === 'missing' && <Tag tone="neutral">缺行</Tag>}
          </span>
        </div>
        <div className={css.swtDesc}>{v.degraded && v.reason ? `原因：${v.reason}` : v.desc}</div>
      </div>
      <span className={paused ? `${css.sst} ${css.sstPaused}` : css.sst}>
        <span>{v.status}</span>
        <Switch
          aria-label={v.title}
          checked={v.degraded}
          disabled={!toggleable}
          tone={paused ? 'danger' : undefined}
          onChange={onToggle}
        />
      </span>
    </div>
  )
}

function ToggleModal({ view: v, onClose }: { view: SwitchView; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateSecurity()
  const degrade = !v.degraded
  const [reason, setReason] = useState('')
  const [error, setError] = useState('')

  const save = useMutation({
    mutationFn: (body: { enabled: boolean; reason: string }) => api.post(`v1/switches/${encodeURIComponent(v.code)}`, switchSaved, { body }),
    onSuccess: () => {
      toast(`「${v.title}」${degrade ? '已开启' : '已关闭'}`)
      void invalidate('switches')
      void invalidate('audit')
      onClose()
    },
    onError: (e) => fail(e),
  })

  // 降级（关掉注册、登录、下单等）影响所有人：长按确认；不通过校验或失败就抛出，让长按键复原。恢复照旧点一下
  const submit = async () => {
    const err = validateSwitchReason(degrade, reason)
    setError(err)
    if (err) throw new Error(err)
    await save.mutateAsync(switchBody(degrade, reason))
  }

  return (
    <Modal
      open
      onClose={() => !save.isPending && onClose()}
      dismissible={!save.isPending}
      eyebrow={v.code}
      title={`${degrade ? '开启' : '关闭'}「${v.title}」？`}
      actions={
        <>
          <Button size="dialog" disabled={save.isPending} onClick={onClose}>
            取消
          </Button>
          {degrade ? (
            <HoldButton busy={save.isPending} onConfirm={submit}>
              按住开启
            </HoldButton>
          ) : (
            <Button size="dialog" variant="primary" busy={save.isPending} onClick={() => void submit().catch(() => {})}>
              关闭
            </Button>
          )}
        </>
      }
    >
      <div className={css.form}>
        {degrade && v.note && <p className={css.lead}>{v.note}</p>}
        <TextArea
          label={degrade ? '原因（必填）' : '原因（可选）'}
          rows={2}
          value={reason}
          error={error}
          placeholder={degrade ? '例如：支付渠道故障，暂停下单' : '例如：故障已恢复'}
          disabled={save.isPending}
          onChange={(e) => setReason(e.target.value)}
        />
      </div>
    </Modal>
  )
}
