import { useState } from 'react'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { signOut, useRuntime } from '../../../shell/runtime'
import { formatDate } from '../../../core/format'
import { QueryView, Status } from '../../../ui'
import { Avatar, Btn, Row, Rows, SectionTitle } from '../../kit'
import { displayName, useCustomerMe } from '../../queries'
import { NotificationsCard } from './Connections'
import { DeviceList } from './DeviceList'
import { useBeginTwoFactor, useSessions, useTelegram, useTwoFactor } from './queries'
import { shortUserId, twoFactorState } from './logic'
import { PasswordSheet } from './PasswordSheet'
import { QuickLoginSheet, useQuickLogin } from './QuickLoginSheet'
import { TwoFactorSheet } from './TwoFactorSheet'

// 账号安全：是谁 → 登录保护（密码、两步验证）→ 登录的设备 → 通知（Telegram 与每类提醒发到哪）→ 退出登录。
// 分组参考 Plausible 的安全设置，行的写法（名字、现状、一个动作）参考 Dropbox Dash；行上只写现状，后果写在点开的弹层里。

/** 是谁：邮箱最显眼；ID 与注册日期放不下时整项换行，不从中间断开 */
function Identity({ name, email, id, since }: { name: string; email: string; id: string; since: string }) {
  return (
    <section data-slot="identity" aria-label="账号" className="flex items-center gap-4 rounded-[20px] bg-card p-4 shadow-[var(--lift)] min-[960px]:p-6">
      <Avatar name={name} size="lg" solid />
      <div className="min-w-0">
        <div className="text-heading wrap-anywhere">{email}</div>
        <div className="mt-1 flex flex-wrap gap-x-4 gap-y-0.5 text-label text-muted-foreground tabular-nums">
          <span title={id}>用户 ID {shortUserId(id)}</span>
          <span>注册于 {since}</span>
        </div>
      </div>
    </section>
  )
}

export default function Account() {
  const runtime = useRuntime()
  const me = useCustomerMe()
  const quick = useQuickLogin()
  const twoFactor = useTwoFactor()
  const begin = useBeginTwoFactor()
  // 设备有几台事先不知道：设备列表到了再画下面的分区，内容到了下面不挪
  const devicesReady = !useSessions().isPending
  const notifyReady = !useTelegram().isPending && devicesReady

  const [pwOpen, setPwOpen] = useState(false)
  const [qlOpen, setQlOpen] = useState(false)
  const [tfOpen, setTfOpen] = useState(false)

  const tf = twoFactor.data
  const state = tf && twoFactorState(tf)

  function openTwoFactor() {
    if (!tf) return void twoFactor.refetch()
    setTfOpen(true)
    if (!tf.enabled) begin.mutate()
  }

  return (
    <>
      {me.isPending ? (
        <SkeletonOf label="账号信息加载中">
          <Identity name="" email="name@example.com" id="00000000" since="2026-01-01" />
        </SkeletonOf>
      ) : (
        <QueryView query={me} rows={1} isEmpty={() => false} empty={null}>
          {(m) => <Identity name={displayName(m) || m.email} email={m.email} id={m.user_id} since={formatDate(m.created_at)} />}
        </QueryView>
      )}

      <SectionTitle>登录保护</SectionTitle>
      <Rows>
        <Row icon="key" title="密码" value="修改" onClick={() => setPwOpen(true)} />
        <Row
          icon="shield"
          title="两步验证"
          sub={state ? <Status tone={state.tone}>{state.text}</Status> : twoFactor.isError ? '状态没取到，点这里重试' : '正在读取…'}
          value={tf ? (tf.enabled ? '管理' : '开启') : undefined}
          valueTone={tf && !tf.enabled ? 'action' : 'text'}
          onClick={openTwoFactor}
        />
      </Rows>

      <DeviceList
        onQuickLogin={() => {
          setQlOpen(true)
          quick.generate()
        }}
      />

      {devicesReady && (
        <>
          <SectionTitle>通知</SectionTitle>
          <NotificationsCard />
        </>
      )}

      {/* 上面通知那块会不会多一行「讨论群」要等 Telegram 状态：等它定了再出，按钮不在手指下面跑 */}
      {notifyReady && (
        <div data-slot="sign-out" className="mt-8 animate-enter">
          <Btn tone="soft" full onClick={() => void signOut(runtime)}>
            退出登录
          </Btn>
        </div>
      )}

      <PasswordSheet open={pwOpen} onClose={() => setPwOpen(false)} />
      <TwoFactorSheet
        open={tfOpen}
        enabled={tf?.enabled ?? false}
        begin={begin}
        onClose={() => {
          setTfOpen(false)
          // 放掉这次的密钥（gcTime 为 0，缓存里也不留）
          begin.reset()
        }}
      />
      <QuickLoginSheet open={qlOpen} onClose={() => setQlOpen(false)} quick={quick} />
    </>
  )
}
