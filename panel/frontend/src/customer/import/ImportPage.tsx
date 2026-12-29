import { useEffect, useRef, useState } from 'react'
// 直接引组件文件：ui/index.ts（kit 的 Sheet 也经它）连带工单图片压缩的 worker，单页构建不能多出文件
import { cx } from '../../ui/cx'
import { Segmented } from '../../ui/Segmented'
import { Btn } from '../kit/Btn'
import { Icon } from '../kit/Icon'
import { Meta } from '../kit/Hero'
import { Row, Rows, SectionTitle } from '../kit/List'
import { PaceBar } from '../kit/PaceBar'
import { appDownload, appLink, importCode } from '../screens/common/apps'
import { CLIENTS, type ClientApp, DEVICE_LABEL, DEVICES, type Device } from '../screens/common/clients'
import css from './ImportPage.module.css'
import { compactBytes as bytes } from '../screens/common/traffic'
import { AppRow, AppRows, appAction } from './AppRow'
import { RenewSheet } from './RenewSheet'
import { useCopy } from './useCopy'
import { expiringSoon, expiryText, isPhone, linkHost, linkTail, missHint, trafficLeft, type ImportData } from './logic'

// ---------------------------------------------------------------------------
// 订阅导入页，一屏看完：套餐、到期、「去续费」与用量（一张卡）→ 订阅链接与加群（一张卡）→ 选设备、每个 App 一行「下载」「导入」→ 店家说明。
// 手机上点了「导入」2 秒后页面还在前台（App 没被拉起来），在列表下面说一次怎么办。
// 只在手机上判：电脑浏览器拉 App 时先弹「要打开吗」，页面一直在前台，判了会冤枉装好的人。
// ---------------------------------------------------------------------------
const MISS_MS = 2000

/** 报给服务端统计（只记数，任何情况都 204）：「copy」或「open:<App 代号>」 */
function report(event: string) {
  if (import.meta.env.DEV || location.pathname === '/import') return
  try {
    navigator.sendBeacon(`${location.pathname.replace(/\/$/, '')}/e`, event)
  } catch {
    // 统计失败不影响页面
  }
}

export function ImportPage({ data, here, inApp = false }: { data: ImportData; here: Device; inApp?: boolean }) {
  const [device, setDevice] = useState<Device>(here)
  const [miss, setMiss] = useState<string | null>(null)
  const timer = useRef(0)
  const [renewing, setRenewing] = useState(false)
  const left = trafficLeft(data)
  // 快用完的线同我的套餐（purchase.ts 的 isLow）：用过 80%
  const low = left !== null && data.used / data.total >= 0.8
  // 零售到期后直接去站点的续费页；分销打开两步弹层（付款、把链接发给店家），链接由分销商填，没填就没有按钮
  const canRenew = data.shop_renew_url !== '' || (data.expired && data.renew_url !== '')
  const renewFirst = data.expired || expiringSoon(data)
  const renewTone = renewFirst ? 'primary' : 'soft'

  const unwatch = () => {
    window.clearTimeout(timer.current)
    timer.current = 0
  }
  useEffect(() => {
    // 不听 blur：iOS 弹「网址无效」时也会 blur，会把提示吞掉。
    // 页面转到后台（App 被拉起来了）时连已经显示的提示一起收掉，回来不再看到「没打开」
    const leave = () => {
      unwatch()
      setMiss(null)
    }
    const hidden = () => document.hidden && leave()
    document.addEventListener('visibilitychange', hidden)
    window.addEventListener('pagehide', leave)
    return () => {
      unwatch()
      document.removeEventListener('visibilitychange', hidden)
      window.removeEventListener('pagehide', leave)
    }
  }, [])

  const opened = (app: string) => {
    const key = importCode(app)
    if (key) report(`open:${key}`)
    unwatch()
    setMiss(null)
    if (!isPhone(here) || device !== here) return
    timer.current = window.setTimeout(() => {
      timer.current = 0
      if (!document.hidden) setMiss(app)
    }, MISS_MS)
  }

  const apps = CLIENTS[device]
  const row = (app: ClientApp, first: boolean) => {
    const link = appLink(app.name, data.link, data.profile, device)
    return (
      <AppRow
        key={app.name}
        app={app}
        device={device}
        download={appDownload(data.downloads, device, app.name)}
        action={
          link ? (
            <Btn {...appAction(first && !data.expired && !(canRenew && renewFirst))} href={link} onClick={() => opened(app.name)} aria-label={`导入到 ${app.name}`}>
              导入
            </Btn>
          ) : (
            <CopyButton inRow link={data.link} label={`复制链接，到 ${app.name} 里粘贴`} />
          )
        }
      />
    )
  }

  return (
    <main className={css.page}>
      {inApp && (
        <p role="status" className={css.openOut}>
          点击右上角，在浏览器中打开
        </p>
      )}
      <header className={css.head}>
        <h1 className={css.title}>{data.title}</h1>
        {location.hash === '#redeemed' && data.link && (
          <p role="status" className={css.tagline}>
            兑换成功，请将订阅添加到 App。
          </p>
        )}
        {data.tagline && <p className={css.tagline}>{data.tagline}</p>}
      </header>

      <section className={css.status} aria-label="用量与到期">
        <div className={css.top}>
          <div className={css.what}>
            {data.plan && <span className={css.plan}>{data.plan}</span>}
            <span className={data.expired || data.paused || expiringSoon(data) ? css.warn : undefined}>
              {data.expired ? '已到期，续费后链接自动恢复' : data.paused ? '已暂停' : expiryText(data)}
            </span>
          </div>
          {data.shop_renew_url ? (
            <Btn size="sm" tone={renewTone} onClick={() => setRenewing(true)}>
              去续费
            </Btn>
          ) : (
            canRenew && (
              <Btn size="sm" tone={renewTone} href={data.renew_url}>
                去续费
              </Btn>
            )
          )}
        </div>
        {/* 剩余流量是来这页最想看的数：大一号，总量跟在后面。不限量的没有剩余，写用了多少 */}
        <div className={css.amount}>
          <span className={css.of}>{left ? '剩余' : '已用'}</span>
          <span className={css.figure}>{bytes(left ? left.bytes : data.used)}</span>
          <span className={css.of}>{left ? `/ ${bytes(data.total)}` : '不限量'}</span>
        </div>
        {left && <PaceBar left={left.ratio} pace={data.time_left || null} low={low} className={cx(css.bar, !low && css.barBrand)} />}
        {data.paused && !data.expired && <Meta size="sm">链接已暂停，登录用户端恢复或联系客服后即可使用</Meta>}
      </section>
      {/* 链接紧跟用量：在微信等内置浏览器里、或 App 不在列表里时，一进来就能复制。
          分销商反馈「很多人不往下滑」：加群和链接放一张卡、留在首屏；浅底按钮，不抢「去续费」和「导入」 */}
      <div className={css.action}>
        <Rows aria-label="订阅链接">
          <Row
            // 先说这是什么，后面跟着看得出是链接的样子。令牌整段藏起来（截图常被发到群里），
            // 只露域名和尾号 4 位，完整链接只经「复制」；域名太长时省略域名、尾号留着
            title={
              <span className={css.linkLine}>
                <span className={css.linkLabel}>订阅链接</span>
                <span className={css.linkHost}>{linkHost(data.link)}</span>
                <span className={css.linkTail}>/…{linkTail(data.link)}</span>
              </span>
            }
            sub="复制到 App 里粘贴，别发给别人"
            end={<CopyButton link={data.link} label="复制链接" />}
          />
          {data.telegram_url && (
            <div className={css.group}>
              <Btn full size="sm" tone="soft" className={css.join} href={data.telegram_url} target="_blank" rel="noopener noreferrer">
                <Icon name="send" />
                {data.telegram_label || '加入 Telegram 群'}
              </Btn>
            </div>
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
      </div>

      <SectionTitle>一键导入</SectionTitle>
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
      <AppRows variant="card" label="App">
        {[...apps.top, ...apps.rest].map((app, i) => row(app, i === 0))}
      </AppRows>

      <p className={css.hint} role="status">
        {miss ? missHint(miss, here) : null}
      </p>

      {/* 店家说明最多 500 字，放在列表上面会把「导入」推出屏幕（xiaobai 12-25 定） */}
      {data.intro && (
        <section aria-label="店家说明">
          <SectionTitle>店家说明</SectionTitle>
          <p className={css.intro}>{data.intro}</p>
        </section>
      )}

      {data.shop_renew_url && <RenewSheet open={renewing} onClose={() => setRenewing(false)} shop={data.shop_renew_url} link={data.link} />}
    </main>
  )
}

function CopyButton({ link, label, inRow = false }: { link: string; label: string; inRow?: boolean }) {
  const { state, copy } = useCopy(link, () => report('copy'))
  return (
    <span className={css.copy}>
      <Btn
        {...(inRow ? appAction(false) : { size: 'sm', tone: 'soft', className: css.copyLink })}
        aria-label={label}
        onClick={copy}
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
