import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { href } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, Card, Checkbox, Input, Modal, QueryView, Segmented, Select, Switch, Tag, useToast } from '../../../ui'
import { Row, RowList, SectionTitle, useAutoSave } from '../../kit'
import { StatusChip } from './ChannelCard'
import { adminAlertBody, formatSender, REGISTRATION_LABEL, registrationAutoBuild, registrationBody, smtpAutoBuild, smtpBody, smtpFormFrom, smtpStatus, type AdminAlert, type RegistrationForm, type SmtpForm, type Tone } from './logic'
import { useSwitches } from '../security/queries'
import { useFailure, useInvalidateSystem, useMailSettings, useTelegramExtras, useTelegramSettings } from './queries'
import { ENCRYPTIONS, mailTested, okResponse, REGISTRATION_MODES, telegramExtrasSchema, type MailSettings, type RegistrationMode, type TelegramExtras } from './schemas'
import css from './notify.module.css'
import sys from './system.module.css'
import { TelegramDialog } from './TelegramCard'

/** 降级开关里与注册有关的两项；还没取到时为 null（摘要只按注册设置写） */
interface SignupSwitches {
  /** 「暂停新用户注册」（auth.registration 关）：缺行也算暂停，与后端 RegistrationPolicy 一致 */
  registrationPaused: boolean
  /** 「暂停邮件投递」（notify.email 关）：缺行算照常；要验证邮箱的注册第 1 步此时回 503 */
  mailPaused: boolean
}

function signupSwitches(rows: readonly { code: string; enabled: boolean }[] | undefined): SignupSwitches | null {
  if (!rows) return null
  const reg = rows.find((r) => r.code === 'auth.registration')
  const mail = rows.find((r) => r.code === 'notify.email')
  return { registrationPaused: !reg || !reg.enabled, mailPaused: mail ? !mail.enabled : false }
}

function registrationSummary(mode: RegistrationMode, verify: boolean, sw: SignupSwitches | null): string {
  const base = `${REGISTRATION_LABEL[mode]}注册 · ${verify ? '需验证邮箱' : '不验证邮箱'}`
  if (sw?.registrationPaused) return `已暂停新用户注册（降级开关）· 设置为${base}`
  if (sw?.mailPaused && verify && mode !== 'closed') return `${base} · 邮件已暂停，新用户暂时注册不了`
  return base
}

function registrationTone(mode: RegistrationMode, verify: boolean, sw: SignupSwitches | null): Tone {
  if (mode === 'closed' || sw?.registrationPaused) return 'muted'
  return sw?.mailPaused && verify ? 'warn' : 'ok'
}

export function ChannelsTab() {
  const mail = useMailSettings()
  const sw = signupSwitches(useSwitches().data)
  const telegram = useTelegramSettings()
  const extras = useTelegramExtras()
  const [open, setOpen] = useState<'mail' | 'telegram' | 'registration' | null>(null)
  const close = () => setOpen(null)
  const tg = telegram.data
  const tgOn = tg?.enabled ?? false
  const tgTag = !tg || !tg.has_token ? { label: '未配置', tone: 'neutral' as const } : tg.enabled ? { label: '已启用', tone: 'ok' as const } : { label: '已停用', tone: 'warn' as const }

  return (
    <div>
      <SectionTitle variant="group">发送渠道</SectionTitle>
      <QueryView query={mail} rows={3} empty={null}>
        {(saved) => {
          const status = smtpStatus(saved)
          const configured = status.tone === 'ok'
          return (
            <Card flush>
              <RowList label="发送渠道">
                <Row
                  title={
                    <span className={css.titleRow}>
                      站内信 <Tag tone="ok">始终开启</Tag>
                    </span>
                  }
                  meta="显示在用户端和后台的铃铛里，无需配置"
                />
                <Row
                  title={
                    <span className={css.titleRow}>
                      邮件 <Tag tone={configured ? 'ok' : 'neutral'}>{configured ? '已配置' : '未配置'}</Tag>
                    </span>
                  }
                  meta={
                    configured ? (
                      <>
                        经 <span className={css.mono}>{saved.smtp_host}</span> 发出 · 发件人 {formatSender(saved.from_name, saved.from_address)}
                      </>
                    ) : (
                      '配好 SMTP 服务器后才能发邮件'
                    )
                  }
                  actions={
                    <Button size="sm" onClick={() => setOpen('mail')}>
                      配置
                    </Button>
                  }
                />
                <Row
                  title={
                    <span className={css.titleRow}>
                      Telegram <Tag tone={tgTag.tone}>{tgTag.label}</Tag>
                    </span>
                  }
                  meta={
                    !tg?.enabled ? (
                      '启用后用户和管理员都能在 Telegram 收到通知'
                    ) : (
                      <>
                        {tg.bot_username ? `Bot @${tg.bot_username}` : null}
                        {tg.bot_username && tg.admin_chat_id !== null ? ' · ' : null}
                        {tg.admin_chat_id !== null ? (
                          <>
                            管理群 <span className={css.mono}>{tg.admin_chat_id}</span>
                          </>
                        ) : null}
                        {!tg.bot_username && tg.admin_chat_id === null ? '启用后用户和管理员都能在 Telegram 收到通知' : null}
                      </>
                    )
                  }
                  actions={
                    <Button size="sm" onClick={() => setOpen('telegram')}>
                      配置
                    </Button>
                  }
                />
              </RowList>
            </Card>
          )
        }}
      </QueryView>

      <SectionTitle variant="group" hint="推送到 Telegram 管理群">
        管理员提醒
      </SectionTitle>
      <QueryView query={extras} rows={2} empty={null}>
        {(saved) => <AdminAlerts saved={saved} enabled={tgOn} />}
      </QueryView>

      <SectionTitle variant="group">注册与验证</SectionTitle>
      <QueryView query={mail} rows={1} empty={null}>
        {(saved) => (
          <Card flush>
            <RowList label="注册与验证">
              <Row
                title={
                  <span className={css.titleRow}>
                    注册模式与邮箱验证
                  </span>
                }
                meta={registrationSummary(saved.registration_mode, saved.email_verification, sw)}
                actions={
                  <Button size="sm" onClick={() => setOpen('registration')}>
                    配置
                  </Button>
                }
              />
            </RowList>
          </Card>
        )}
      </QueryView>

      {/* 弹窗一直挂载：关掉不丢草稿，草稿状态由 onDirtyChange 回报给渠道卡 */}
      <MailDialog open={open === 'mail'} onClose={close} />
      <TelegramDialog open={open === 'telegram'} onClose={close} />
      <RegistrationDialog open={open === 'registration'} onClose={close} />
    </div>
  )
}

// ---------------------------------------------------------------------------
// 管理员提醒：两个开关即时保存（Telegram 未启用时禁用并显示为关）
// ---------------------------------------------------------------------------
const ALERT_ROWS: { key: AdminAlert; label: string; desc: string }[] = [
  { key: 'admin_paid_notify', label: '新订单已支付', desc: '用户付款成功后推送订单号与金额' },
  { key: 'admin_ticket_notify', label: '工单提醒', desc: '新工单与用户回复都推送；已绑定 Telegram 的管理员直接回复提醒消息即可回复工单' },
  { key: 'admin_daily_report', label: '每日日报', desc: '每天站点时间 9 点后推送昨日收入、新购续费、新注册、工单与节点在线，并与前一天对比' },
]

function AdminAlerts({ saved, enabled }: { saved: TelegramExtras; enabled: boolean }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateSystem()
  const save = useMutation({
    mutationFn: (p: { key: AdminAlert; on: boolean }) => api.post('v1/settings/telegram/extras', telegramExtrasSchema, { body: adminAlertBody(saved, p.key, p.on) }),
    onSuccess: (_r, p) => {
      const label = ALERT_ROWS.find((row) => row.key === p.key)?.label ?? p.key
      toast(`${p.on ? '已开启' : '已关闭'}「${label}」提醒`)
      void invalidate('telegram-extras')
    },
    onError: (e) => fail(e),
  })

  return (
    <>
      <Card flush>
        <div className={css.swrList}>
          {ALERT_ROWS.map((row) => (
            <div key={row.key} className={enabled ? css.swr : `${css.swr} ${css.alertDim}`}>
              <span className={css.swrMain}>
                <b className={css.swrLabel}>{row.label}</b>
                <small className={css.swrDesc}>{row.desc}</small>
              </span>
              <Switch aria-label={row.label} checked={enabled && saved[row.key]} disabled={!enabled || save.isPending} onChange={(e) => save.mutate({ key: row.key, on: e.target.checked })} />
            </div>
          ))}
        </div>
      </Card>
      {!enabled && <span className={css.warnText}>Telegram 未启用，先在上面配好并启用才能打开这些提醒。</span>}
    </>
  )
}

// ---------------------------------------------------------------------------
// 邮件弹窗（原 SMTP 卡）
// ---------------------------------------------------------------------------
interface DialogProps {
  open: boolean
  onClose: () => void
}

function MailDialog({ open, onClose }: DialogProps) {
  const mail = useMailSettings()
  if (mail.data === undefined) return null
  return <MailForm saved={mail.data} open={open} onClose={onClose} />
}

/** SMTP：每个字段离开输入框（下拉、勾选是选中）就存；发送测试用的是已存的配置 */
function MailForm({ saved, open, onClose }: DialogProps & { saved: MailSettings }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateSystem()
  const [to, setTo] = useState('')
  const [testErrors, setTestErrors] = useState<Record<string, string>>({})
  const base = smtpFormFrom(saved)
  const auto = useAutoSave({
    saved: () => base,
    build: (f: SmtpForm) => smtpAutoBuild(f, base),
    send: async (body: ReturnType<typeof smtpBody>) => {
      await api.post('v1/settings/mail', okResponse, { body })
      await invalidate('mail')
    },
    fail,
  })
  const errors = { ...testErrors, ...auto.errors }
  const form = auto.form

  const test = useMutation({
    mutationFn: (address: string) => api.post('v1/settings/mail/test', mailTested, { body: { to: address } }),
    onSuccess: (r) => toast(`测试邮件已发送至 ${r.to}`),
    onError: (error) => fail(error, (f) => setTestErrors(f)),
  })

  const status = smtpStatus(saved)
  return (
    <Modal
      open={open}
      onClose={onClose}
      size={640}
      divided
      title="SMTP 邮件"
      headExtra={<StatusChip label={status.label} tone={status.tone} />}
      footerStart={
        <>
          <Input aria-label="测试收件地址" fieldClassName={sys.grow} placeholder="测试收件地址" value={to} error={errors.to} onChange={(e) => setTo(e.target.value)} />
          <Button size="dialog" disabled={auto.dirty || !to.trim()} busy={test.isPending} title={auto.dirty ? '测试用的是已保存的配置，请等保存完成' : undefined} onClick={() => test.mutate(to.trim())}>
            发送测试
          </Button>
        </>
      }
    >
      <div className={css.mailGrid}>
        <Input label="服务器" mono placeholder="smtp.example.com" {...auto.text('host', 'smtp_host')} />
        <Input label="端口" mono inputMode="numeric" {...auto.text('port', 'smtp_port')} />
        <Select
          label="加密"
          options={ENCRYPTIONS.map((v) => ({ value: v, label: v === 'ssl' ? 'SSL' : v === 'tls' ? 'STARTTLS' : '不加密' }))}
          {...auto.pick('encryption')}
        />
        <Input label="用户名" mono {...auto.text('username', 'smtp_username')} />
        <div className={sys.span2}>
          <Input
            label="密码"
            type="password"
            autoComplete="new-password"
            placeholder={saved.has_password ? '已设置，留空不修改' : '未设置'}
            {...auto.text('password', 'smtp_password')}
            disabled={auto.isBusy('password') || form.clearPassword}
          />
          {saved.has_password && (
            <Checkbox
              className={sys.inlineCheck}
              label="清除已存密码"
              checked={form.clearPassword}
              disabled={auto.isBusy('clearPassword')}
              onChange={(e) => void auto.commit(['clearPassword', 'password'], { clearPassword: e.target.checked, password: '' })}
            />
          )}
        </div>
        <Input
          label="发件人"
          fieldClassName={sys.span2}
          mono
          placeholder="Pandora <noreply@example.com>"
          {...auto.text('sender', 'from_address')}
          error={errors.from_address ?? errors.from_name}
        />
        {auto.dirty && <p className={`${sys.span2} ${css.dirtyNote}`}>还有没保存下去的内容（保存中，或校验没通过）；发送测试用的是已保存的配置。</p>}
      </div>
    </Modal>
  )
}

// ---------------------------------------------------------------------------
// 注册弹窗（原注册卡）
// ---------------------------------------------------------------------------
function RegistrationDialog({ open, onClose }: Pick<DialogProps, 'open' | 'onClose'>) {
  const mail = useMailSettings()
  const sw = signupSwitches(useSwitches().data)
  if (mail.data === undefined) return null
  return <RegistrationForm saved={mail.data} sw={sw} open={open} onClose={onClose} />
}

/** 注册模式、邮箱验证选中即存（弹窗里没有保存按钮） */
function RegistrationForm({ saved, sw, open, onClose }: { saved: MailSettings; sw: SignupSwitches | null; open: boolean; onClose: () => void }) {
  const api = useApi()
  const fail = useFailure()
  const invalidate = useInvalidateSystem()
  const base: RegistrationForm = { mode: saved.registration_mode, verify: saved.email_verification }
  const auto = useAutoSave({
    saved: () => base,
    build: (f: RegistrationForm) => registrationAutoBuild(f, base, saved),
    send: async (body: ReturnType<typeof registrationBody>) => {
      await api.post('v1/settings/mail', okResponse, { body })
      await invalidate('mail')
    },
    fail,
  })
  const value = auto.form
  const status = { label: registrationSummary(saved.registration_mode, saved.email_verification, sw), tone: registrationTone(saved.registration_mode, saved.email_verification, sw) }
  const modeStatus = auto.statusOf('mode')
  const verifyStatus = auto.statusOf('verify')
  return (
    <Modal open={open} onClose={onClose} size={640} divided title="注册与验证" headExtra={<StatusChip label={status.label} tone={status.tone} />}>
      <p className={css.notePlain}>
        实际能否注册还受降级开关控制：「暂停新用户注册」打开时一律不能注册；「暂停邮件投递」打开时，要验证邮箱的注册会提示稍后再试，用户端也不显示找回密码与邮件登录。开关在 <a href={href('/security/protect/settings')}>安全 › 防御 › 设置</a> 的降级开关卡。改完即生效。
      </p>
      <div className={css.regRow}>
        <span className={css.regLabel}>注册模式{modeStatus ? ` · ${modeStatus}` : ''}</span>
        <Segmented
          label="注册模式"
          value={value.mode}
          options={REGISTRATION_MODES.map((m) => ({ value: m, label: REGISTRATION_LABEL[m] }))}
          onChange={(mode) => void auto.commit(['mode'], { mode })}
        />
      </div>
      <div>
        <Switch
          label={verifyStatus ? `注册时验证邮箱（发送验证码） · ${verifyStatus}` : '注册时验证邮箱（发送验证码）'}
          {...auto.toggle('verify')}
        />
        {auto.errors.email_verification && (
          <div className={sys.error} role="alert">
            {auto.errors.email_verification}
          </div>
        )}
      </div>
    </Modal>
  )
}
