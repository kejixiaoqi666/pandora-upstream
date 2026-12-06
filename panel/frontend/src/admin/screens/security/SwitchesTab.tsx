import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, Card, Empty, HoldButton, Modal, QueryView, Switch, Tag, TextArea, useToast } from '../../../ui'
import { switchBody, switchViews, validateSwitchReason, type SwitchView } from './logic'
import { useFailure, useInvalidateSecurity, useSwitches } from './queries'
import { switchSaved } from './schemas'
import css from './security.module.css'

export function SwitchesTab() {
  const switches = useSwitches()
  const [target, setTarget] = useState<SwitchView | null>(null)

  return (
    <div className={css.stack}>
      <QueryView query={switches} rows={6} isEmpty={(rows) => rows.length === 0} empty={<Empty title="没有降级开关" description="这个租户还没有初始化开关；新开关缺行时按「未暂停」处理。" />}>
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
    <div className={paused ? `${css.swt} ${css.swtPaused}` : css.swt}>
      <div className={css.swtMain}>
        <div className={css.swtTitle}>
          <span className={css.swtName}>{v.title}</span>
          <span className={css.swtCode}>{v.code}</span>
          {v.kind === 'missing' && <Tag tone="neutral">缺行</Tag>}
        </div>
        <div className={css.swtDesc}>{v.desc}</div>
        {v.note && <div className={css.swtImp}>{v.note}</div>}
        {v.degraded && v.reason && <div className={css.swtWhy}>原因：{v.reason}</div>}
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
        <p className={css.lead}>{degrade ? v.desc : '恢复后这项功能立即可用。'}</p>
        {degrade && v.note && <p className={css.swtImp}>{v.note}</p>}
        <TextArea
          label={degrade ? '原因（必填）' : '原因（可选）'}
          rows={2}
          value={reason}
          error={error}
          placeholder={degrade ? '例如：支付渠道故障，暂停下单' : '例如：故障已恢复'}
          disabled={save.isPending}
          onChange={(e) => setReason(e.target.value)}
        />
        <p className={css.note}>切换会写入审计，并广播给在线管理员。</p>
      </div>
    </Modal>
  )
}
