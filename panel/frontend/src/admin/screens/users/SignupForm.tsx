import {
  Globe02Icon,
  Mail01Icon,
  MailRemove01Icon,
  Robot01Icon,
} from '@hugeicons-pro/core-stroke-rounded'
import { useQueryClient } from '@tanstack/react-query'
import { useId, useMemo, useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Card, Checkbox, Input, QueryView, Select, Switch } from '../../../ui'
import { RadioCards, SectionTitle, SettingRow, useAutoSave } from '../../kit'
import { useFailure } from '../../actions'
import { UK, usePlanOptions, useSignupSettings } from './api'
import styles from './Signup.module.css'
import {
  CAPTCHA_KEYS,
  EMAIL_SUFFIX_MAX,
  captchaEnabled,
  isEmailSuffix,
  normalizeEmailSuffix,
  signupAutoBuild,
  signupFormFrom,
  signupSettingsSchema,
  type SignupForm,
  type SignupSettings,
} from './signupSettings'

export type SignupSection = 'growth' | 'security'

const CAPTCHA_MODE_OPTIONS = [
  { value: 'always' as const, title: '每次都验证', description: '注册、找回密码、邮件登录、口令登录每次都要过验证' },
  { value: 'suspicious' as const, title: '只在异常来源上验证', description: '平时不弹；防御中心判为异常的来源（请求太频繁、机房出口、扫描器）才弹。要在「防御 › 防御设置 › 网站防御」里打开「先要求人机验证」' },
]

type CaptchaChoice = 'turnstile' | 'recaptcha_v3' | 'recaptcha_v2'

const CAPTCHA_RADIO_OPTIONS = [
  {
    value: 'turnstile' as const,
    title: 'Cloudflare Turnstile',
    description: '多数访客不用操作，可疑时要点一下',
  },
  {
    value: 'recaptcha_v3' as const,
    title: 'Google reCAPTCHA v3',
    description: '不打断访客，按分数拦截',
  },
  {
    value: 'recaptcha_v2' as const,
    title: 'Google reCAPTCHA v2',
    description: '勾选「我不是机器人」，可疑时要选图',
  },
]

/**
 * 注册设置面板：按 section 显示「安全（人机验证 + 注册限制）」或「营销（注册试用 + 邀请与登录）」
 */
export function SignupSettingsPanel({ section }: { section: SignupSection }) {
  const settings = useSignupSettings()
  return (
    <QueryView query={settings} rows={4} empty={null}>
      {(saved) => <SignupSettingsForm saved={saved} section={section} />}
    </QueryView>
  )
}

function SignupSettingsForm({ saved, section }: { saved: SignupSettings; section: SignupSection }) {
  const api = useApi()
  const fail = useFailure()
  const client = useQueryClient()
  const plans = usePlanOptions()
  const [lastProvider, setLastProvider] = useState<CaptchaChoice>(() =>
    saved.captcha_provider === 'recaptcha_v3' || saved.captcha_provider === 'recaptcha_v2' || saved.captcha_provider === 'turnstile'
      ? saved.captcha_provider
      : 'turnstile',
  )
  const inviteNeverId = useId()
  const mailLinkId = useId()
  const baseline = signupFormFrom(saved)
  const refresh = () => client.invalidateQueries({ queryKey: [...UK, 'signup-settings'] })

  const auto = useAutoSave({
    saved: () => baseline,
    build: (f: SignupForm) => signupAutoBuild(f, saved),
    send: async (body: Record<string, unknown>) => {
      await api.post('v1/settings/signup', signupSettingsSchema, { body })
      await refresh()
    },
    fail,
  })
  const form = auto.form
  const errors = auto.errors
  // 人机验证的键一起提交：开启要等密钥填齐（离开输入框时一并保存），免得先开后补把注册与登录锁住
  const commitCaptcha = (patch?: Partial<SignupForm>) => void auto.commit([...CAPTCHA_KEYS], patch)
  const captchaText = (key: 'captcha_site_key' | 'captcha_secret' | 'recaptcha_v3_threshold') => ({ ...auto.text(key), onBlur: () => commitCaptcha() })

  // 邮箱后缀：一行逗号隔开的文本，离开输入框时规整、校验、去重后保存
  const [suffixText, setSuffixText] = useState(() => saved.email_suffixes.join(','))
  const [suffixError, setSuffixError] = useState('')
  const commitSuffixes = () => {
    const parts = suffixText.split(/[,，、;；\s]+/).map(normalizeEmailSuffix).filter(Boolean)
    const next = [...new Set(parts)]
    const bad = next.find((s) => !isEmailSuffix(s))
    if (bad) return setSuffixError(`「${bad}」不是有效的后缀，例如 gmail.com`)
    if (next.length > EMAIL_SUFFIX_MAX) return setSuffixError(`最多 ${EMAIL_SUFFIX_MAX} 个后缀`)
    setSuffixText(next.join(','))
    void auto.commit(['email_suffixes'], { email_suffixes: next })
  }

  const planOptions = useMemo(
    () => (plans.data ?? []).map((p) => ({ value: p.id, label: p.name })),
    [plans.data],
  )

  const disabled = auto.isBusy('captcha_provider')
  const mailLinkDisabled = !saved.mail_configured && !form.mail_link_login
  const captchaOn = captchaEnabled(form)
  const captchaProvider: CaptchaChoice =
    form.captcha_provider === 'recaptcha_v2' || form.captcha_provider === 'recaptcha_v3' || form.captcha_provider === 'turnstile'
      ? form.captcha_provider
      : lastProvider

  const mailLinkDesc = saved.mail_configured
    ? '用户端登录页多一个「邮件登录」，链接 15 分钟内有效、只能用一次'
    : '需要先在「设置 › 通知渠道」配好发信'

  if (section === 'security') {
    return (
      <div className={styles.stack}>
        <SectionTitle variant="group" hint="注册、找回密码、邮件登录的第 1 步和口令登录先过验证">
          人机验证
        </SectionTitle>
        <Card flush>
          <SettingRow
            focus="captcha"
            icon={Robot01Icon}
            title="开启人机验证"
            description="关闭时注册、找回密码、邮件登录、口令登录都不做验证"
            checked={captchaOn}
            disabled={disabled}
            onChange={(on) => {
              if (!on) {
                if (form.captcha_provider) setLastProvider(form.captcha_provider as CaptchaChoice)
                commitCaptcha({ captcha_provider: '' })
                return
              }
              commitCaptcha({ captcha_provider: lastProvider })
            }}
          >
            <div className={styles.revealStack}>
              <p className={styles.fieldLabel}>验证服务</p>
              <RadioCards
                label="验证服务"
                options={CAPTCHA_RADIO_OPTIONS}
                value={captchaProvider}
                columns={3}
                onChange={(v) => {
                  setLastProvider(v)
                  commitCaptcha({ captcha_provider: v })
                }}
              />
              <p className={styles.fieldLabel}>触发方式</p>
              <RadioCards
                label="触发方式"
                options={CAPTCHA_MODE_OPTIONS}
                value={form.captcha_mode}
                columns={2}
                onChange={(v) => void auto.commit(['captcha_mode'], { captcha_mode: v })}
              />
              <div className={styles.fieldGrid}>
                <Input
                  label="站点密钥"
                  mono
                  hint="site key，会下发到用户端页面"
                  {...captchaText('captcha_site_key')}
                />
                <Input
                  label="服务端密钥"
                  type="password"
                  autoComplete="off"
                  hint="secret，只能写入，保存后不再显示；离开输入框就会保存"
                  {...captchaText('captcha_secret')}
                  placeholder={saved.has_captcha_secret ? '已保存，留空不改' : '未设置'}
                  disabled={auto.isBusy('captcha_secret') || form.clear_secret}
                />
              </div>
              {saved.has_captcha_secret && (
                <Checkbox
                  label="清除已保存的服务端密钥"
                  checked={form.clear_secret}
                  disabled={disabled}
                  onChange={(e) =>
                    commitCaptcha({
                      clear_secret: e.target.checked,
                      captcha_secret: e.target.checked ? '' : form.captcha_secret,
                    })
                  }
                />
              )}
              {form.captcha_provider === 'recaptcha_v3' && (
                <Input
                  label="分数阈值"
                  mono
                  inputMode="decimal"
                  hint="0–1，低于这个分数拒绝；0.5 是 Google 建议的起点"
                  className={styles.inputThreshold}
                  {...captchaText('recaptcha_v3_threshold')}
                />
              )}
            </div>
          </SettingRow>
          {errors.captcha_provider && (
            <p className={styles.alert} role="alert">
              {errors.captcha_provider}
            </p>
          )}
        </Card>

        <SectionTitle variant="group">注册限制</SectionTitle>
        <Card flush>
          <SettingRow
            focus="email_suffix"
            icon={Mail01Icon}
            title="邮箱后缀白名单"
            description="只允许这些后缀的邮箱注册；关闭时不限"
            {...auto.row('email_suffix_whitelist_enabled')}
          >
            <Input
              aria-label="邮箱后缀"
              mono
              value={suffixText}
              placeholder="gmail.com,qq.com"
              onChange={(e) => {
                setSuffixText(e.target.value)
                setSuffixError('')
              }}
              onBlur={commitSuffixes}
              disabled={auto.isBusy('email_suffixes') || !auto.form.email_suffix_whitelist_enabled}
            />
            <p className={styles.hint}>用逗号隔开，改完点空白处保存</p>
            {(suffixError || errors.email_suffixes) && (
              <p className={styles.alert} role="alert">
                {suffixError || errors.email_suffixes}
              </p>
            )}
          </SettingRow>
          <SettingRow
            icon={MailRemove01Icon}
            title="禁止 Gmail 别名"
            description="拦掉 gmail.com、googlemail.com 里带「.」或「+」的地址，例如 k.liu+1@gmail.com"
            {...auto.row('gmail_alias_block')}
          />
          <SettingRow
            focus="signup_limit"
            icon={Globe02Icon}
            title="注册 IP 限额"
            description="同一个 IP 短时间内注册太多次就拒绝"
            {...auto.row('ip_limit_enabled')}
          >
            <div className={styles.sent}>
              同一 IP 每
              <Input
                aria-label="分钟"
                mono
                inputMode="numeric"
                className={styles.inputMinutes}
                {...auto.text('ip_limit_window_minutes')}
                disabled={auto.isBusy('ip_limit_window_minutes') || !auto.form.ip_limit_enabled}
              />
              分钟内最多注册
              <Input
                aria-label="次数"
                mono
                inputMode="numeric"
                className={styles.inputCount}
                {...auto.text('ip_limit_count')}
                disabled={auto.isBusy('ip_limit_count') || !auto.form.ip_limit_enabled}
              />
              次
            </div>
            <p className={styles.hint}>分钟 1–1440，次数 1–1000</p>
          </SettingRow>
        </Card>
      </div>
    )
  }

  return (
    <div className={styles.growthCards}>
      <Card title="注册试用">
        <div className={styles.fieldGrid}>
          <Select
            label="试用套餐"
            emptyOption="不试用"
            options={planOptions}
            {...auto.pick('trial_plan_id')}
          />
          <Input
            label="试用时长（小时）"
            mono
            inputMode="numeric"
            {...auto.text('trial_hours')}
          />
        </div>
        <p className={styles.hint}>0 表示关闭；每人只发一次，不建订单</p>
      </Card>

      <Card
        title="邀请与登录"
      >
        <div className={styles.growthBody}>
          <Input
            label="每人最多同时持有的邀请码"
            mono
            inputMode="numeric"
            className={styles.inputInviteMax}
            {...auto.text('invite_max_codes')}
          />
          <div className={styles.swr}>
            <div className={styles.swrText}>
              <span className={styles.swrTitle} id={inviteNeverId}>邀请码永不失效</span>
              <span className={styles.swrDesc}>关闭后每个个人邀请码只能邀请 1 人，有人用它注册后就失效，用户可以再生成新的；用户端邀请页会写明这一点。后台发的码不受影响</span>
            </div>
            <Switch
              aria-labelledby={inviteNeverId}
              {...auto.toggle('invite_never_expire')}
            />
          </div>
          <div className={styles.swr}>
            <div className={styles.swrText}>
              <span className={styles.swrTitle} id={mailLinkId}>邮件链接登录</span>
              <span className={styles.swrDesc}>{mailLinkDesc}</span>
            </div>
            <Switch
              aria-labelledby={mailLinkId}
              {...auto.toggle('mail_link_login')}
              disabled={auto.isBusy('mail_link_login') || mailLinkDisabled}
            />
          </div>
          {errors.mail_link_login && (
            <p className={styles.alert} role="alert">
              {errors.mail_link_login}
            </p>
          )}
        </div>
      </Card>
    </div>
  )
}
