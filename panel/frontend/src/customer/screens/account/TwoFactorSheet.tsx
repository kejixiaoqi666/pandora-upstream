import { useState, type FormEvent } from 'react'
import { isApiError } from '../../../core/api-error'
import { saveFile } from '../../../core/download'
import { failureText } from '../../../core/error-ref'
import { codeProblem, normalizeCode } from '../../../core/second-factor'
import { groupSecret, recoveryCodesFilename, recoveryCodesText, type TwoFactorSetup } from '../../../core/two-factor'
import { HoldButton, Input, PasswordInput, useToast } from '../../../ui'
import { Btn, Sheet } from '../../kit'
import { useSiteName } from '../../appearance'
import { useCustomerMe } from '../../queries'
import { copyText } from '../../../core/clipboard'
import css from './Account.module.css'
import { useBeginTwoFactor, useDisableTwoFactor, useEnableTwoFactor, useRegenerateRecoveryCodes, useTwoFactor } from './queries'
import { twoFactorLead } from './logic'

type Step =
  | { kind: 'intro' }
  | { kind: 'setup'; setup: TwoFactorSetup }
  | { kind: 'manage' }
  | { kind: 'confirm'; action: 'disable' | 'regenerate' }
  | { kind: 'codes'; codes: string[]; regenerated: boolean }

/**
 * 账号安全「两步验证」：没开时直接进设置（扫码 → 输码 → 存恢复码），开着时先看状态，再选重新生成恢复码或关闭。
 * 每次打开重新挂载（`open` 为假时不渲染），步骤与输入不跨次保留。
 */
export function TwoFactorSheet({ open, enabled, onClose }: { open: boolean; enabled: boolean; onClose: () => void }) {
  return open ? <TwoFactorFlow enabled={enabled} onClose={onClose} /> : null
}

function TwoFactorFlow({ enabled, onClose }: { enabled: boolean; onClose: () => void }) {
  const [step, setStep] = useState<Step>(enabled ? { kind: 'manage' } : { kind: 'intro' })
  switch (step.kind) {
    case 'intro':
      return <IntroStep onClose={onClose} onStarted={(setup) => setStep({ kind: 'setup', setup })} />
    case 'setup':
      return <SetupStep setup={step.setup} onClose={onClose} onEnabled={(codes) => setStep({ kind: 'codes', codes, regenerated: false })} />
    case 'codes':
      return <CodesStep codes={step.codes} regenerated={step.regenerated} onClose={onClose} />
    case 'confirm':
      return (
        <ConfirmStep
          action={step.action}
          onClose={onClose}
          onBack={() => setStep({ kind: 'manage' })}
          onRegenerated={(codes) => setStep({ kind: 'codes', codes, regenerated: true })}
        />
      )
    default:
      return <ManageStep onClose={onClose} onPick={(action) => setStep({ kind: 'confirm', action })} />
  }
}

/** 没开时先说明；点「开始设置」才生成密钥（签发类请求只在点击回调里发，同账号再生成时旧密钥作废） */
function IntroStep({ onClose, onStarted }: { onClose: () => void; onStarted: (setup: TwoFactorSetup) => void }) {
  const begin = useBeginTwoFactor()
  return (
    <Sheet
      open
      onClose={onClose}
      title="开启两步验证"
      actions={
        <>
          <Btn tone="soft" onClick={onClose}>
            取消
          </Btn>
          <Btn tone="hot" busy={begin.isPending} onClick={() => begin.mutate(undefined, { onSuccess: onStarted })}>
            开始设置
          </Btn>
        </>
      }
    >
      <p className={css.sheetLead}>开启后，登录时除了密码，还要输入手机验证器 App 上的 6 位动态码。密码泄露了，别人也登不进来。</p>
      <p className={css.sheetLead}>先在手机上装一个验证器 App，如 Google Authenticator、微软 Authenticator 或 1Password。开启后其他设备会下线，需要重新登录。</p>
      {begin.isError && (
        <p className={css.formError} role="alert">
          {failureText(begin.error, '生成失败，请稍后重试')}
        </p>
      )}
    </Sheet>
  )
}

function SetupStep({ setup, onClose, onEnabled }: { setup: TwoFactorSetup; onClose: () => void; onEnabled: (codes: string[]) => void }) {
  const toast = useToast()
  const enable = useEnableTwoFactor()
  const [code, setCode] = useState('')
  const [error, setError] = useState<string | null>(null)

  async function copySecret() {
    const ok = await copyText(setup.secret)
    toast(ok ? '密钥已复制' : '复制失败，请手动选择', ok ? undefined : 'danger')
  }

  function submit(event?: FormEvent) {
    event?.preventDefault()
    const problem = codeProblem(code, false)
    if (problem) return setError(problem)
    setError(null)
    enable.mutate(normalizeCode(code), {
      onSuccess: (out) => onEnabled(out.recovery_codes),
      // 422 落在输入框；409（别的标签页已开启、密钥过期）与 5xx 写原因
      onError: (err) => setError((isApiError(err) ? err.fields.code : undefined) ?? failureText(err, '开启失败，请稍后重试')),
    })
  }

  return (
    <Sheet
      open
      onClose={onClose}
      dismissible={!enable.isPending}
      title="开启两步验证"
      actions={
        <>
          <Btn tone="soft" onClick={onClose} disabled={enable.isPending}>
            取消
          </Btn>
          <Btn tone="hot" type="submit" form="tf-setup" busy={enable.isPending}>
            确认开启
          </Btn>
        </>
      }
    >
      <ol className={css.tfSteps}>
        <li>在手机上打开验证器 App，扫描下面的二维码。</li>
        <li>输入 App 上显示的 6 位动态码，确认能对上。</li>
      </ol>
      <div className={css.tfQrRow}>
        <img className={css.tfQr} src={setup.qr} width={148} height={148} alt="两步验证二维码，用验证器 App 扫描" />
        <div className={css.tfManual}>
          <small>扫不了就手动输入密钥</small>
          <code>{groupSecret(setup.secret)}</code>
          <button type="button" className={css.capLink} onClick={() => void copySecret()}>
            复制密钥
          </button>
        </div>
      </div>
      <form id="tf-setup" onSubmit={submit} noValidate>
        <Input
          label="动态码"
          autoComplete="one-time-code"
          inputMode="numeric"
          maxLength={8}
          placeholder="6 位数字"
          value={code}
          onChange={(e) => {
            setCode(e.target.value)
            setError(null)
          }}
          error={error ?? undefined}
        />
      </form>
    </Sheet>
  )
}

function CodesStep({ codes, regenerated, onClose }: { codes: string[]; regenerated: boolean; onClose: () => void }) {
  const toast = useToast()
  const site = useSiteName()
  const email = useCustomerMe().data?.email ?? ''

  function download() {
    const text = recoveryCodesText(site, email, codes, new Date())
    saveFile(new Blob([text], { type: 'text/plain;charset=utf-8' }), recoveryCodesFilename(site))
  }
  async function copyAll() {
    const ok = await copyText(codes.join('\n'))
    toast(ok ? '恢复码已复制' : '复制失败，请手动抄下来', ok ? undefined : 'danger')
  }

  return (
    <Sheet
      open
      onClose={onClose}
      title={regenerated ? '新的恢复码' : '已开启，存好恢复码'}
      actions={
        <>
          <Btn tone="soft" onClick={download}>
            下载恢复码
          </Btn>
          <Btn onClick={onClose}>我已存好</Btn>
        </>
      }
    >
      <p className={css.sheetLead}>
        {regenerated ? '旧的恢复码已全部作废。' : '其他设备已下线，重新登录时要输入动态码。'}
        手机不在身边时，登录可以用一个恢复码代替动态码，每个只能用一次。这些码只显示这一次，请下载或抄下来放好。
      </p>
      <ul className={css.tfCodes} aria-label="恢复码">
        {codes.map((c) => (
          <li key={c}>{c}</li>
        ))}
      </ul>
      <button type="button" className={css.capLink} onClick={() => void copyAll()}>
        复制全部
      </button>
    </Sheet>
  )
}

function ManageStep({ onClose, onPick }: { onClose: () => void; onPick: (action: 'disable' | 'regenerate') => void }) {
  const status = useTwoFactor()
  return (
    <Sheet
      open
      onClose={onClose}
      title="两步验证"
      actions={
        <>
          <Btn tone="danger" onClick={() => onPick('disable')}>
            关闭两步验证
          </Btn>
          <Btn tone="soft" onClick={() => onPick('regenerate')}>
            重新生成恢复码
          </Btn>
        </>
      }
    >
      <p className={css.sheetLead}>{status.data ? twoFactorLead(status.data) : '已开启。'}</p>
    </Sheet>
  )
}

/** 关闭，或重新生成恢复码：都要当前密码加一个动态码或恢复码 */
function ConfirmStep({
  action,
  onClose,
  onBack,
  onRegenerated,
}: {
  action: 'disable' | 'regenerate'
  onClose: () => void
  onBack: () => void
  onRegenerated: (codes: string[]) => void
}) {
  const toast = useToast()
  const email = useCustomerMe().data?.email ?? ''
  const disable = useDisableTwoFactor()
  const regenerate = useRegenerateRecoveryCodes()
  const busy = disable.isPending || regenerate.isPending
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const [recovery, setRecovery] = useState(false)
  const [errors, setErrors] = useState<{ password?: string; code?: string; form?: string }>({})
  const isRegen = action === 'regenerate'

  function fail(err: unknown) {
    const what = isRegen ? '生成失败，请稍后重试' : '关闭失败，请稍后重试'
    if (isApiError(err) && (err.fields.password || err.fields.code)) return setErrors({ password: err.fields.password, code: err.fields.code })
    setErrors({ form: failureText(err, what) })
  }

  // 关闭（降低账号安全）与重新生成（旧恢复码全部作废）都是高风险，确认键长按（design-spec-customer 第 9 节）。
  // 按满后先查输入：没填好就抛出，按钮退回初始状态、错误落在输入框；接口失败同样抛出
  async function confirm() {
    const local = { password: password ? undefined : '请输入当前密码', code: codeProblem(code, recovery) ?? undefined }
    setErrors(local)
    if (local.password || local.code) throw new Error('invalid')
    const body = { password, code: normalizeCode(code) }
    try {
      if (isRegen) {
        onRegenerated((await regenerate.mutateAsync(body)).recovery_codes)
        return
      }
      await disable.mutateAsync(body)
    } catch (err) {
      fail(err)
      throw err
    }
    toast('两步验证已关闭')
    onClose()
  }

  return (
    <Sheet
      open
      onClose={onClose}
      dismissible={!busy}
      title={isRegen ? '重新生成恢复码' : '关闭两步验证'}
      actions={
        <>
          <Btn tone="soft" onClick={onBack} disabled={busy}>
            返回
          </Btn>
          {isRegen ? (
            <HoldButton onConfirm={confirm} confirmAgainLabel="再点一次确认重新生成" doneLabel="已生成">
              按住重新生成
            </HoldButton>
          ) : (
            <HoldButton onConfirm={confirm} confirmAgainLabel="再点一次确认关闭" doneLabel="已关闭">
              按住关闭两步验证
            </HoldButton>
          )}
        </>
      }
    >
      <p className={css.sheetLead}>
        {isRegen ? '生成新的 10 个恢复码，旧的（含没用过的）全部作废，已登录的设备不受影响。' : '关闭后登录只要密码。'}
        先确认是你本人：输入当前密码和一个动态码。
      </p>
      {/* 没有提交按钮：在输入框里按回车不执行，执行只经下面的长按 */}
      <form id="tf-confirm" className={css.form} onSubmit={(e) => e.preventDefault()} noValidate>
        {/* 给密码管理器认账号用，不显示 */}
        <input type="email" name="username" autoComplete="username" value={email} readOnly hidden />
        <PasswordInput
          label="当前密码"
          autoComplete="current-password"
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          error={errors.password}
        />
        <Input
          label={recovery ? '恢复码' : '动态码'}
          autoComplete="one-time-code"
          inputMode={recovery ? 'text' : 'numeric'}
          maxLength={recovery ? 16 : 8}
          placeholder={recovery ? '10 位字母和数字' : '6 位数字'}
          value={code}
          onChange={(e) => setCode(e.target.value)}
          error={errors.code}
        />
        <button
          type="button"
          className={css.capLink}
          onClick={() => {
            setRecovery((r) => !r)
            setCode('')
            setErrors((e) => ({ ...e, code: undefined }))
          }}
        >
          {recovery ? '用验证器 App 上的动态码' : '手机不在身边？用恢复码'}
        </button>
        {errors.form && (
          <p className={css.formError} role="alert">
            {errors.form}
          </p>
        )}
      </form>
    </Sheet>
  )
}
