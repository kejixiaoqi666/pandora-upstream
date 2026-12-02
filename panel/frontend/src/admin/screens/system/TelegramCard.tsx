import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { useAutoSave } from '../../kit'
import { Button, Input, Modal, QueryView, Switch, Tag, TextArea, useToast } from '../../../ui'
import {
  extrasAutoBuild,
  extrasFormFrom,
  parseChatId,
  telegramAutoBuild,
  telegramFormFrom,
  telegramStatus,
  type ExtrasForm,
  type TelegramForm,
  TOPIC_FIELDS,
} from './logic'
import { useFailure, useInvalidateSystem, useTelegramExtras, useTelegramSettings } from './queries'
import { telegramExtrasSchema, telegramSaved, telegramTested, type TelegramExtras, type TelegramSettings } from './schemas'
import css from './system.module.css'

/**
 * Telegram 渠道配置弹窗（一直挂载，由页面控制 open）：
 * 主设置与扩展设置是两个接口，各用一份「改完即存」；发送测试用的是已保存的配置。
 */
export function TelegramDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  const main = useTelegramSettings()
  const extras = useTelegramExtras()
  if (main.data && extras.data) return <TelegramDialogForm open={open} onClose={onClose} savedMain={main.data} savedExtras={extras.data} />
  // 两份数据没齐时组件挂在页面上不画任何东西；打开了才在弹窗里显示加载中 / 出错
  if (!open) return null
  return (
    <Modal open onClose={onClose} size={640} title="Telegram">
      {main.data ? (
        <QueryView query={extras} rows={4} empty={null}>
          {() => null}
        </QueryView>
      ) : (
        <QueryView query={main} rows={4} empty={null}>
          {() => null}
        </QueryView>
      )}
    </Modal>
  )
}

const MAIN_KEYS = ['enabled', 'token', 'chatId', 'username'] as const

function TelegramDialogForm({
  open,
  onClose,
  savedMain,
  savedExtras,
}: {
  open: boolean
  onClose: () => void
  savedMain: TelegramSettings
  savedExtras: TelegramExtras
}) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateSystem()
  const [testErrors, setTestErrors] = useState<Record<string, string>>({})
  const [to, setTo] = useState('')

  const baseMain = telegramFormFrom(savedMain)
  const baseExtras = extrasFormFrom(savedExtras)
  const main = useAutoSave({
    saved: () => baseMain,
    build: (f: TelegramForm) => telegramAutoBuild(f, baseMain, savedMain),
    send: async (body: object) => {
      await api.post('v1/settings/telegram', telegramSaved, { body })
      await invalidate('telegram')
    },
    fail,
  })
  const extras = useAutoSave({
    saved: () => baseExtras,
    build: (f: ExtrasForm) => extrasAutoBuild(f, baseExtras, savedExtras),
    send: async (body: TelegramExtras) => {
      await api.post('v1/settings/telegram/extras', telegramExtrasSchema, { body })
      await invalidate('telegram-extras')
    },
    fail,
  })
  const errors = { ...testErrors, ...main.errors, ...extras.errors }
  const dirty = main.dirty || extras.dirty
  // 主设置的键一起提交：启用要等 Bot 用户名填好，填好后离开输入框时一并保存
  const commitMain = () => void main.commit([...MAIN_KEYS])

  const test = useMutation({
    mutationFn: (chat: number | null) => api.post('v1/settings/telegram/test', telegramTested, { body: chat === null ? {} : { chat_id: chat } }),
    onSuccess: () => toast('Telegram 测试消息已发送'),
    onError: (e) => fail(e, (f) => setTestErrors(f)),
  })

  const sendTest = () => {
    const chat = parseChatId(to)
    if (!chat.ok) return setTestErrors({ chat_id: 'chat id 必须是非 0 整数' })
    if (chat.value === null && savedMain.admin_chat_id === null) return setTestErrors({ chat_id: '请填写要接收测试消息的 chat id，或先保存管理员群组 chat id' })
    setTestErrors({})
    test.mutate(chat.value)
  }

  const status = telegramStatus(savedMain)
  const enabledStatus = main.statusOf('enabled')
  return (
    <Modal
      open={open}
      onClose={onClose}
      size={640}
      divided
      title="Telegram"
      headExtra={<Tag tone={status.tone === 'muted' ? 'neutral' : status.tone}>{status.label}</Tag>}
      footerStart={
        <>
          <Input
            size="sm"
            aria-label="测试 chat id"
            mono
            fieldClassName={css.grow}
            placeholder={savedMain.admin_chat_id === null ? '接收测试的 chat id' : '留空发送到管理员群组'}
            value={to}
            error={errors.chat_id}
            onChange={(e) => setTo(e.target.value)}
          />
          <Button size="sm" disabled={dirty} busy={test.isPending} title={dirty ? '测试用的是已保存的配置，请等保存完成' : undefined} onClick={sendTest}>
            发送测试
          </Button>
        </>
      }
    >
      <div className={css.formGrid}>
        <div className={css.span2}>
          <Switch
            label={enabledStatus ? `启用 Telegram 通知 · ${enabledStatus}` : '启用 Telegram 通知'}
            checked={main.form.enabled}
            disabled={main.isBusy('enabled')}
            onChange={(e) => void main.commit([...MAIN_KEYS], { enabled: e.target.checked })}
          />
        </div>
        <Input
          label="Bot Token"
          fieldClassName={css.span2}
          type="password"
          autoComplete="off"
          mono
          placeholder={savedMain.has_token ? '已设置，留空不修改' : '未设置'}
          {...main.text('token', 'bot_token')}
          onBlur={commitMain}
        />
        <Input
          label="管理员群组 Chat ID"
          mono
          inputMode="numeric"
          placeholder="如 -1002231180042"
          hint="测试消息的默认目标；收款、工单提醒也发到这个群"
          {...main.text('chatId', 'admin_chat_id')}
          onBlur={commitMain}
        />
        <Input label="Bot 用户名" mono placeholder="@pandora_notify_bot" {...main.text('username', 'bot_username')} onBlur={commitMain} />
        <div className={`${css.span2} ${css.sectionHead}`}>管理员群组话题</div>
        <div className={`${css.span2} ${css.faint}`}>
          管理员群组开了「话题」时，按类别发到各自的话题；留空发到群主线。话题 id 是话题链接 t.me/c/…/<b>数字</b> 最后一段；话题被删时自动改发群主线。
        </div>
        {TOPIC_FIELDS.map((t) => (
          <Input key={t.key} label={t.label} mono inputMode="numeric" placeholder="留空 = 群主线" hint={t.hint} {...extras.text(t.form, t.key)} />
        ))}
        <div className={`${css.span2} ${css.sectionHead}`}>机器人与群组</div>
        <div className={css.span2}>
          <Switch label="/sub 命令：在 Telegram 里发订阅链接" {...extras.toggle('subCommand')} />
          <div className={css.faint}>订阅链接等同于账号凭据，私聊里发出后谁拿到都能用；缺省关闭</div>
        </div>
        <div className={css.span2}>
          <TextArea
            label="/start 欢迎文案"
            placeholder="留空使用内置欢迎语"
            hint="用户直接发 /start（不带绑定码）时回复这段；最多 1000 字"
            rows={3}
            {...extras.text('startMessage', 'start_message')}
          />
        </div>
        <div className={css.span2}>
          <Switch label="入群审核" {...extras.toggle('joinReview')} />
          <div className={css.faint}>用户申请加入下面的用户群时，已绑定账号、账号未停用且有有效订阅的自动通过，否则拒绝。群要开启「申请加入」，bot 要是群管理员并有邀请成员权限</div>
        </div>
        <Input label="用户群 Chat ID" mono inputMode="numeric" placeholder="如 -1001234567890" {...extras.text('userGroupChatId', 'user_group_chat_id')} />
        <Input
          label="讨论群链接"
          placeholder="https://t.me/…"
          hint="填了以后用户端「账号 → Telegram」显示这个入口"
          {...extras.text('discussLink', 'discuss_link')}
        />
        {dirty && <div className={`${css.span2} ${css.warn}`}>还有没保存下去的内容（保存中，或校验没通过）；发送测试用的是已保存的配置。</div>}
      </div>
    </Modal>
  )
}
