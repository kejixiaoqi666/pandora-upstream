import { useEffect, useRef, useState } from 'react'
// 直接引组件文件：ui/index.ts（kit 的 Sheet 也经它）连带工单图片压缩的 worker，单页构建不能多出文件
import { Segmented } from '../../ui/Segmented'
import { Btn } from '../kit/Btn'
import { Bar, Hero, Meta } from '../kit/Hero'
import { Row, Rows, SectionTitle } from '../kit/List'
import { appLink, copyText, DEVICES, type Device } from '../screens/common/clients'
import css from './ImportPage.module.css'
import { appKey, appsFor, expiryText, isPhone, linkTail, missHint, usageRatio, usageText, type ImportData } from './model'

// ---------------------------------------------------------------------------
// 订阅导入页：上面一张卡说这份还能用多少、到哪天；下面按设备列 App「添加」；再下面是复制链接与加群。
// 手机上点了「添加」2 秒后页面还在前台（App 没被拉起来），在列表下面说一次「多半还没装」，iOS 附 App Store 链接。
// 只在手机上判：电脑浏览器拉 App 时先弹「要打开吗」，页面一直在前台，判了会冤枉装好的人。
// ---------------------------------------------------------------------------
const ICONS = import.meta.glob<string>('./icons/*.webp', { eager: true, query: '?url', import: 'default' })
const iconOf = (key: string | null) => (key ? (ICONS[`./icons/${key}.webp`] ?? null) : null)

const DEVICE_LABEL: Readonly<Record<Device, string>> = { ios: 'iPhone', android: '安卓', mac: 'Mac', windows: 'Windows' }
const MISS_MS = 2000

/** 报给服务端统计（只记数，任何情况都 204）：「copy」或「open:<App 代号>」 */
function report(event: string) {
  if (import.meta.env.DEV) return
  try {
    navigator.sendBeacon(`${location.pathname.replace(/\/$/, '')}/e`, event)
  } catch {
    // 统计失败不影响页面
  }
}

export function ImportPage({ data, here }: { data: ImportData; here: Device }) {
  const [device, setDevice] = useState<Device>(here)
  const [miss, setMiss] = useState<string | null>(null)
  const timer = useRef(0)
  const ratio = usageRatio(data)

  const unwatch = () => {
    window.clearTimeout(timer.current)
    timer.current = 0
  }
  useEffect(() => {
    // 不听 blur：iOS 弹「网址无效」时也会 blur，会把提示吞掉
    const hidden = () => document.hidden && unwatch()
    document.addEventListener('visibilitychange', hidden)
    window.addEventListener('pagehide', unwatch)
    return () => {
      unwatch()
      document.removeEventListener('visibilitychange', hidden)
      window.removeEventListener('pagehide', unwatch)
    }
  }, [])

  const opened = (app: string) => {
    const key = appKey(app)
    if (key) report(`open:${key}`)
    unwatch()
    setMiss(null)
    if (!isPhone(here) || device !== here) return
    timer.current = window.setTimeout(() => {
      timer.current = 0
      if (!document.hidden) setMiss(app)
    }, MISS_MS)
  }

  const hint = miss ? missHint(miss, here) : null
  const apps = appsFor(device)

  return (
    <main className={css.page}>
      <h1 className={css.title}>{data.title}</h1>

      <Hero className={css.hero} aria-label="用量与到期">
        <p className={css.plan}>{data.plan}</p>
        <Meta>{usageText(data)}</Meta>
        {ratio !== null && <Bar value={ratio} low={ratio >= 0.8} label="已用流量" />}
        {data.expired ? (
          <div className={css.expired}>
            <p className={css.warn}>已到期，续费后这条链接自动恢复。</p>
            {data.renew_url && <Btn href={data.renew_url}>去续费</Btn>}
          </div>
        ) : (
          <Meta>{expiryText(data)}</Meta>
        )}
      </Hero>

      <SectionTitle>添加到 App</SectionTitle>
      <Segmented
        className={css.devices}
        label="这台设备"
        value={device}
        onChange={(d) => {
          unwatch()
          setMiss(null)
          setDevice(d)
        }}
        options={DEVICES.map((d) => ({ value: d, label: DEVICE_LABEL[d] }))}
      />
      <Rows aria-label="App">
        {apps.map((app, i) => {
          const link = appLink(app.name, data.link, data.profile, device)
          const icon = iconOf(appKey(app.name))
          return (
            <Row
              key={app.name}
              lead={
                icon ? (
                  <img className={css.icon} src={icon} alt="" />
                ) : (
                  <span className={css.letter} aria-hidden="true">
                    {app.name[0]}
                  </span>
                )
              }
              title={app.name}
              // 「复制链接后手动粘贴」与右边的「复制」说的是同一件事，只留按钮
              sub={(link && app.note) || undefined}
              end={
                link ? (
                  <Btn size="sm" tone={i === 0 && !data.expired ? 'primary' : 'soft'} href={link} onClick={() => opened(app.name)} aria-label={`添加到 ${app.name}`}>
                    添加
                  </Btn>
                ) : (
                  <CopyButton link={data.link} label={`复制链接，到 ${app.name} 里粘贴`} />
                )
              }
            />
          )
        })}
      </Rows>
      <p className={css.note} role="status">
        {hint ? (
          <>
            {hint.text}
            {hint.store && (
              <>
                {' '}
                <a href={hint.store} target="_blank" rel="noopener noreferrer">
                  去 App Store 下载
                </a>
              </>
            )}
          </>
        ) : isPhone(here) ? null : (
          '点了没反应，就是还没装这个 App。'
        )}
      </p>

      <SectionTitle>手动添加</SectionTitle>
      <Rows aria-label="订阅链接">
        <Row title={`链接 …${linkTail(data.link)}`} sub="谁拿到都能用，别发给别人" end={<CopyButton link={data.link} label="复制链接" />} />
        {data.telegram_url && (
          <Row
            title="Telegram 群"
            sub="通知和答疑"
            end={
              <Btn size="sm" tone="soft" href={data.telegram_url} target="_blank" rel="noopener noreferrer">
                加入
              </Btn>
            }
          />
        )}
      </Rows>
      {data.shortlink_url && (
        <p className={css.note}>
          App 认不出链接？
          <a href={data.shortlink_url} target="_blank" rel="noopener noreferrer">
            换成短链再试
          </a>
        </p>
      )}
    </main>
  )
}

function CopyButton({ link, label }: { link: string; label: string }) {
  const [state, setState] = useState<'idle' | 'done' | 'failed'>('idle')
  useEffect(() => {
    if (state !== 'done') return
    const t = window.setTimeout(() => setState('idle'), 1500)
    return () => window.clearTimeout(t)
  }, [state])
  return (
    <span className={css.copy}>
      <Btn
        size="sm"
        tone="soft"
        aria-label={label}
        onClick={() =>
          void copyText(link).then((ok) => {
            setState(ok ? 'done' : 'failed')
            if (ok) report('copy')
          })
        }
      >
        {state === 'done' ? '已复制' : '复制'}
      </Btn>
      {state === 'failed' && (
        <span className={css.manual} role="status">
          复制失败，长按选中：<span className={css.mono}>{link}</span>
        </span>
      )}
    </span>
  )
}
