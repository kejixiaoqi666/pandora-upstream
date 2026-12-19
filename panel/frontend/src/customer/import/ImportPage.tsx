import { useEffect, useRef, useState } from 'react'
// 直接引组件文件：ui/index.ts（kit 的 Sheet 也经它）连带工单图片压缩的 worker，单页构建不能多出文件
import { Segmented } from '../../ui/Segmented'
import { useModalDialog } from '../../ui/useModalDialog'
import modal from '../../ui/Modal.module.css'
import sheet from '../kit/Sheet.module.css'
import { Btn } from '../kit/Btn'
import { Icon } from '../kit/Icon'
import { Bar, Meta } from '../kit/Hero'
import { Row, Rows, SectionTitle } from '../kit/List'
import { copyText } from '../../core/clipboard'
import { appLink, CLIENTS, type ClientApp, DEVICES, type Device } from '../screens/common/clients'
import css from './ImportPage.module.css'
import { compactBytes as bytes } from '../screens/common/traffic'
import { appKey, expiryText, isPhone, linkHost, linkTail, missHint, shadowrocketConfigScheme, usageRatio, type ImportData } from './logic'

// ---------------------------------------------------------------------------
// 订阅导入页，一屏看完：套餐与用量（一张卡）→ 订阅链接与复制 → 加群 → 选设备、每个 App 一行「导入」。
// 手机上点了「导入」2 秒后页面还在前台（App 没被拉起来），在列表下面说一次「多半还没装」，iOS 附 App Store 链接。
// 只在手机上判：电脑浏览器拉 App 时先弹「要打开吗」，页面一直在前台，判了会冤枉装好的人。
// ---------------------------------------------------------------------------
const ICONS = import.meta.glob<string>('./icons/*.webp', { eager: true, query: '?url', import: 'default' })
const iconOf = (key: string | null) => (key ? (ICONS[`./icons/${key}.webp`] ?? null) : null)

const DEVICE_LABEL: Readonly<Record<Device, string>> = { ios: 'iPhone', android: '安卓', mac: 'Mac', windows: 'Windows' }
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

export function ImportPage({ data, here }: { data: ImportData; here: Device }) {
  const [device, setDevice] = useState<Device>(here)
  const [miss, setMiss] = useState<string | null>(null)
  const [choices, setChoices] = useState<{ nodes: string; config: string } | null>(null)
  const closeChoices = () => setChoices(null)
  const dialog = useModalDialog(choices !== null, closeChoices, true)
  const timer = useRef(0)
  const ratio = usageRatio(data)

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

  const openShadowrocket = () => {
    setChoices(null)
    opened('Shadowrocket')
  }

  const hint = miss ? missHint(miss, here) : null
  const apps = CLIENTS[device]
  const row = (app: ClientApp, first: boolean) => {
    const link = appLink(app.name, data.link, data.profile, device)
    const config = app.name === 'Shadowrocket' && device === 'ios' ? shadowrocketConfigScheme(data.shadowrocket_config_link) : null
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
            <Btn
              size="sm"
              tone={first && !data.expired ? 'primary' : 'soft'}
              href={config ? undefined : link}
              aria-haspopup={config ? 'dialog' : undefined}
              onClick={() => config ? setChoices({ nodes: link, config }) : opened(app.name)}
              aria-label={`导入到 ${app.name}`}
            >
              {config ? '一键导入' : '导入'}
            </Btn>
          ) : (
            <CopyButton link={data.link} label={`复制链接，到 ${app.name} 里粘贴`} />
          )
        }
      />
    )
  }

  return (
    <main className={css.page}>
      <h1 className={css.title}>{data.title}</h1>
      {location.hash === '#redeemed' && data.link && (
        <p role="status" className={css.tagline}>
          兑换成功，请将订阅添加到 App。
        </p>
      )}
      {data.tagline && <p className={css.tagline}>{data.tagline}</p>}

      <section className={css.status} aria-label="用量与到期">
        {data.plan && <span className={css.plan}>{data.plan}</span>}
        {/* 用量是来这页最想看的数：大一号放在中间，总量跟在后面 */}
        <div className={css.amount}>
          <span className={css.used}>{bytes(data.used)}</span>
          <span className={css.of}>{data.total > 0 ? `/ ${bytes(data.total)}` : '不限量'}</span>
          {/* 用量这一行右边只放短状态（日期、长期有效、已到期），长说明放到进度条下面，窄屏也不折行 */}
          {!data.pending && (
            <span className={css.until}>
              <Meta>{data.expired ? <span className={css.warn}>已到期</span> : data.paused ? <span className={css.warn}>已暂停</span> : expiryText(data)}</Meta>
            </span>
          )}
        </div>
        {ratio !== null && <Bar value={ratio} low={ratio >= 0.8} label="已用流量" className={ratio >= 0.8 ? undefined : css.barBrand} />}
        {(data.expired || data.paused || data.pending) && (
          // 和右边的状态、进度条右端对齐
          <div className={css.after}>
            <Meta size="sm">{data.expired ? '续费后这条链接自动恢复' : data.paused ? '链接已暂停，登录用户端恢复或联系客服后即可使用' : data.expire_text}</Meta>
          </div>
        )}
      </section>
      {data.expired && data.renew_url && (
        <Btn full className={css.action} href={data.renew_url}>
          去续费
        </Btn>
      )}
      {/* 链接紧跟用量：在微信等内置浏览器里、或 App 不在列表里时，一进来就能复制 */}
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
      {/* 分销商反馈「很多人不往下滑」：加群放首屏，次按钮，不抢「导入」 */}
      {data.telegram_url && (
        <Btn full tone="soft" className={css.action} href={data.telegram_url} target="_blank" rel="noopener noreferrer">
          <Icon name="send" />
          加入 Telegram 群
        </Btn>
      )}

      {data.intro && (
        <section className={css.intro} aria-label="店家说明">
          <SectionTitle>店家说明</SectionTitle>
          <p>{data.intro}</p>
        </section>
      )}

      <SectionTitle>一键导入</SectionTitle>
      <Segmented
        className={css.devices}
        label="这台设备"
        value={device}
        onChange={(d) => {
          unwatch()
          setMiss(null)
          setChoices(null)
          setDevice(d)
        }}
        options={DEVICES.map((d) => ({ value: d, label: DEVICE_LABEL[d] }))}
      />
      <Rows aria-label="App">{[...apps.top, ...apps.rest].map((app, i) => row(app, i === 0))}</Rows>

      <p className={css.hint} role="status">
        {hint ? (
          <>
            {hint.lead}
            {hint.store && (
              <>
                {' '}
                <a href={hint.store.url} target="_blank" rel="noopener noreferrer">
                  {hint.store.label}
                </a>
              </>
            )}
            {hint.tail}
          </>
        ) : null}
      </p>

      <dialog {...dialog} className={modal.overlay} aria-labelledby="import-title">
        <div data-dialog-panel="" tabIndex={-1} className={`${modal.panel} ${css.importSheet}`}>
          <div className={modal.head}>
            <div className={modal.titleRow}>
              <h2 id="import-title" className={modal.title}>导入到 Shadowrocket</h2>
              <button type="button" className={sheet.close} aria-label="关闭" onClick={closeChoices}>×</button>
            </div>
          </div>
          {choices && (
            <div className={`${modal.body} ${css.importChoices}`}>
              <a href={choices.nodes} onClick={openShadowrocket}>
                <strong>导入节点订阅</strong>
                <span>只添加节点，保留当前 DNS 和分流规则。</span>
              </a>
              <a href={choices.config} onClick={openShadowrocket}>
                <strong>导入完整配置</strong>
                <span>启用后使用订阅提供的 DoH 和分流规则。</span>
              </a>
              <p>若仅限导入一次，请重新开放导入后再添加另一项。</p>
            </div>
          )}
        </div>
      </dialog>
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
