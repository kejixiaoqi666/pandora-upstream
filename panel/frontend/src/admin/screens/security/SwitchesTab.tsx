import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { SectionTitle } from '../../kit'
import { Button, Card, Empty, HoldButton, Input, Modal, QueryView, Switch, Tag, TextArea, useToast } from '../../../ui'
import {
  SWITCH_ACCOUNTS_MAX,
  accountsSummary,
  liveAccounts,
  pauseAccountsNote,
  switchBody,
  switchViews,
  validateAccountEmail,
  validateSwitchReason,
  type SwitchView,
} from './switches'
import { useFailure, useInvalidateSecurity, useSwitches } from './queries'
import { switchSaved, switchSchema, type SwitchAccount } from './schemas'
import css from './security.module.css'

const GROUPS = [
  { title: '日常功能', hint: '平时都开着，出事时关', optional: false },
  { title: '按需开启', hint: '默认关着，用到再开', optional: true },
] as const

export function SwitchesTab() {
  const switches = useSwitches()
  const [target, setTarget] = useState<SwitchView | null>(null)
  // 名单弹窗只记开关码，内容跟着列表查询走（加入、移出后列表重取）
  const [listCode, setListCode] = useState<string | null>(null)

  return (
    <div className={css.stack}>
      <QueryView query={switches} rows={6} isEmpty={(rows) => rows.length === 0} empty={<Empty title="没有降级开关" />}>
        {(rows) => {
          const views = switchViews(rows)
          const listed = views.find((v) => v.code === listCode)
          return (
            <>
              {GROUPS.map((g) => {
                const lines = views.filter((v) => v.optional === g.optional)
                return (
                  lines.length > 0 && (
                    <section key={g.title}>
                      <SectionTitle variant="group" hint={g.hint}>
                        {g.title}
                      </SectionTitle>
                      <Card flush>
                        {lines.map((v) => (
                          <SwitchLine key={v.code} view={v} onToggle={() => setTarget(v)} onAccounts={() => setListCode(v.code)} />
                        ))}
                      </Card>
                    </section>
                  )
                )
              })}
              {listed && <AccountsModal view={listed} onClose={() => setListCode(null)} />}
            </>
          )
        }}
      </QueryView>
      {target && <ToggleModal view={target} onClose={() => setTarget(null)} />}
    </div>
  )
}

function SwitchLine({ view: v, onToggle, onAccounts }: { view: SwitchView; onToggle: () => void; onAccounts: () => void }) {
  const toggleable = v.kind === 'toggle'
  const summary = accountsSummary(v)
  return (
    <div className={css.swt}>
      <div className={css.swtMain}>
        <div className="tag-end">
          <span className={css.swtName}>{v.title}</span>
          <span title={v.kind === 'missing' ? `库里没有这一行，按${v.degraded ? '关着' : '开着'}处理，不能切换` : undefined}>
            {v.kind === 'missing' && <Tag tone="neutral">缺行</Tag>}
          </span>
        </div>
        <div className={css.swtDesc}>{v.degraded && v.reason ? `${v.desc}。原因：${v.reason}` : v.desc}</div>
        {v.accountScoped && (
          <div className={css.swtAccts}>
            {summary && <span>{summary}</span>}
            <Button variant="text" size="xs" onClick={onAccounts}>
              {v.accounts.length === 0 ? '先给指定账号开放' : `账号名单（${v.accounts.length}）`}
            </Button>
          </div>
        )}
      </div>
      <span className={css.sst}>
        <Tag tone={!v.degraded ? 'ok' : v.optional ? 'neutral' : 'danger'}>{v.degraded ? '已关闭' : '开着'}</Tag>
        <Switch
          aria-label={v.title}
          checked={!v.degraded}
          disabled={!toggleable}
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
    mutationFn: (body: { enabled: boolean; reason?: string }) => api.post(`v1/switches/${encodeURIComponent(v.code)}`, switchSaved, { body }),
    onSuccess: () => {
      toast(`「${v.title}」${degrade ? '已关闭' : '已打开'}`)
      void invalidate('switches')
      void invalidate('audit')
      onClose()
    },
    onError: (e) => fail(e),
  })

  // 关掉（注册、下单等）影响所有人：长按确认；不通过校验或失败就抛出，让长按键复原。打开点一下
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
      title={`${degrade ? '关闭' : '打开'}「${v.title}」？`}
      actions={
        <>
          <Button size="dialog" disabled={save.isPending} onClick={onClose}>
            取消
          </Button>
          {degrade ? (
            <HoldButton busy={save.isPending} onConfirm={submit}>
              按住关闭
            </HoldButton>
          ) : (
            <Button size="dialog" variant="primary" busy={save.isPending} onClick={() => void submit().catch(() => {})}>
              打开
            </Button>
          )}
        </>
      }
    >
      <div className={css.form}>
        {degrade && v.note && <p className={css.lead}>{v.note}</p>}
        {degrade && pauseAccountsNote(v) && <p className={css.lead}>{pauseAccountsNote(v)}</p>}
        {/* 原因只在关闭时必填；打开时不问 */}
        {degrade && (
          <TextArea
            label="原因（必填）"
            rows={2}
            value={reason}
            error={error}
            placeholder="例如：支付渠道故障，暂停下单"
            disabled={save.isPending}
            onChange={(e) => setReason(e.target.value)}
          />
        )}
      </div>
    </Modal>
  )
}

/** 发布开关的账号名单：全站关着时只有名单里的账号能用。按邮箱加入、逐个移出，改完几秒内生效，每次改动写审计 */
function AccountsModal({ view: v, onClose }: { view: SwitchView; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateSecurity()
  const [email, setEmail] = useState('')
  const [error, setError] = useState('')
  const add = useMutation({
    mutationFn: (body: { email: string }) => api.post(`v1/switches/${encodeURIComponent(v.code)}/accounts`, switchSchema, { body }),
    onSuccess: () => {
      toast(`已加入「${email.trim()}」`)
      setEmail('')
      void invalidate('switches')
      void invalidate('audit')
    },
    onError: (e) => fail(e, (f) => setError(f.email ?? Object.values(f)[0] ?? '操作失败')),
  })
  const remove = useMutation({
    mutationFn: (a: SwitchAccount) => api.delete(`v1/switches/${encodeURIComponent(v.code)}/accounts/${encodeURIComponent(a.user_id)}`, switchSchema),
    onSuccess: (_, a) => {
      toast(`已移出「${a.email || '已注销的账号'}」`)
      void invalidate('switches')
      void invalidate('audit')
    },
    onError: (e) => fail(e),
  })

  const submit = () => {
    const err = validateAccountEmail(email, v.accounts.length)
    setError(err)
    if (!err) add.mutate({ email: email.trim() })
  }
  const live = liveAccounts(v)

  return (
    <Modal
      open
      onClose={onClose}
      eyebrow={v.code}
      title={`「${v.title}」的账号名单`}
      actions={
        <Button size="dialog" onClick={onClose}>
          完成
        </Button>
      }
    >
      <div className={css.form}>
        <p className={css.lead}>
          {v.degraded
            ? `现在全站关着，名单里的 ${live} 个账号可以先用，别人不受影响。`
            : '现在全站开着，名单暂不起作用；以后关闭时，名单里的账号仍能使用。'}
          改动几秒内生效，停用或注销的账号自动不算。
        </p>
        <form
          className="field-action"
          onSubmit={(e) => {
            e.preventDefault()
            submit()
          }}
        >
          <Input
            aria-label="账号邮箱"
            type="email"
            autoComplete="off"
            placeholder="输入账号邮箱"
            value={email}
            error={error}
            disabled={add.isPending}
            onChange={(e) => {
              setEmail(e.target.value)
              if (error) setError('')
            }}
          />
          <Button type="submit" busy={add.isPending}>
            加入
          </Button>
        </form>
        <div className={css.acctHead}>
          已加入 {v.accounts.length} / {SWITCH_ACCOUNTS_MAX}
        </div>
        {v.accounts.length === 0 ? (
          <p className={css.note}>还没有账号。</p>
        ) : (
          <ul className={css.acctList}>
            {v.accounts.map((a) => (
              <li key={a.user_id} className={css.acctRow}>
                <span className={a.active ? css.acctEmail : `${css.acctEmail} ${css.acctOff}`}>{a.email || '已注销的账号'}</span>
                {!a.active && <Tag tone="neutral">已停用，不算</Tag>}
                <Button
                  variant="danger"
                  size="xs"
                  busy={remove.isPending && remove.variables?.user_id === a.user_id}
                  disabled={remove.isPending}
                  onClick={() => remove.mutate(a)}
                >
                  移出
                </Button>
              </li>
            ))}
          </ul>
        )}
      </div>
    </Modal>
  )
}
