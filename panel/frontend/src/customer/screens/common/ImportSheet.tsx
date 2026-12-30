import { useEffect, useState } from 'react'
import { Segmented } from '@/components/ui/segmented'
import { cn } from '@/lib/utils'
import { Reveal, useToast } from '../../../ui'
import { Btn, LinkChip, Sheet } from '../../kit'
import { copyText } from '../../../core/clipboard'
import { AppRow, AppRows, appAction } from '../../import/AppRow'
import { appDownload, appLink, downloadFor, extraDownloads } from './apps'
import { CLIENTS, DEVICE_LABEL, DEVICES, detectDevice, guessDeviceFromName, shareMessage, type Device } from './clients'
import { useClientDownloads } from './downloads'
import { More } from './Flow'
import { LinkBox } from './LinkBox'
import { SHEET_END } from './PayMethodPicker'
import type { Naming } from './purchase'
import { QrCode } from './qr'
import { importGuardNote, useOpenImport, useReportLinkCopied, useSubscriptionLinks, type Subscription } from './subscriptions'

// ---------------------------------------------------------------------------
// 「添加到 App」：列出这台设备（按 UA 猜系统，分段里能改）能用的全部 App，一行一个，和订阅导入页同一种行（import/AppRow）；
// 要给别的设备时切过去，按备注名猜系统，主按钮是「复制链接和说明，发给对方」，扫码收进「对方就在你旁边？」。
// 我的套餐里是弹层（ImportSheet）；买好、兑换好、换好新链接的完成页直接摆在页面上（AddToApp）。
// ---------------------------------------------------------------------------
type Where = 'here' | 'other'

const WHERE: readonly { value: Where; label: string }[] = [
  { value: 'here', label: '这台设备' },
  { value: 'other', label: '别的设备' },
]

const MUTED = 'my-0 text-label text-muted-foreground'

export interface ImportTarget {
  sub: Subscription
  url: string
}

const useGuardNote = (subId: string) => importGuardNote(useSubscriptionLinks().data?.find((l) => l.subscription_id === subId)?.import)

/**
 * 弹层高度：宽屏顶边钉住、只往下长，碰底在里面滚（ui/Modal）；手机上贴着屏幕底，里面一变高矮，上面刚点的分段就跟着跳，
 * 所以手机上定高（同 Modal 的上限 90dvh），换设备、复制、展开二维码都只在里面变
 */
const SHEET_HEIGHT = 'max-sm:h-[90dvh]'

export function ImportSheet({ target, naming, onClose }: { target: ImportTarget | null; naming: Naming; onClose: () => void }) {
  return (
    <Sheet open={target !== null} onClose={onClose} className={SHEET_HEIGHT} title={target ? `把${naming.multi ? `「${naming.sn(target.sub)}」` : '这份'}添加到 App` : ''}>
      {target && <SheetBody key={target.sub.id} target={target} naming={naming} onClose={onClose} />}
    </Sheet>
  )
}

function SheetBody({ target, naming, onClose }: { target: ImportTarget; naming: Naming; onClose: () => void }) {
  const { sub, url } = target
  // 订阅导入限时：打开弹层就开这一份的导入窗口（弹层里的一键导入、复制、扫码都在窗口内）
  const openImport = useOpenImport()
  useEffect(() => openImport(sub.id), [sub.id]) // eslint-disable-line react-hooks/exhaustive-deps -- 每次打开只开一次
  const guardNote = useGuardNote(sub.id)
  return (
    <div className={SHEET_END}>
      {guardNote && (
        <p className={cn(MUTED, 'pb-4')} role="note">
          {guardNote}
        </p>
      )}
      <ImportPanel sub={sub} url={url} naming={naming} onAdded={onClose} />
    </div>
  )
}

/**
 * 完成页上的「添加到 App」。订阅导入限时开着时不直接列 App：窗口要用户点了才开，一打开页面就开会白白耗掉时限，
 * 点「添加」时才开又赶不上 App 马上来取；这时照旧给链接框，点「添加到 App」开弹层。
 */
export function AddToApp({ sub, url, naming, title }: { sub: Subscription; url: string | undefined; naming: Naming; title: string }) {
  const [sheet, setSheet] = useState(false)
  const guarded = useGuardNote(sub.id) !== null
  return (
    <>
      <h3 className="text-heading">{title}</h3>
      {url && !guarded ? <ImportPanel sub={sub} url={url} naming={naming} /> : <LinkBox sub={sub} url={url} naming={naming} label="新链接" onImport={() => setSheet(true)} />}
      <ImportSheet target={sheet && url ? { sub, url } : null} naming={naming} onClose={() => setSheet(false)} />
    </>
  )
}

const SEG = 'flex w-full [&>button]:flex-1'
/** 设备分段：拉满整行，按文字宽分、剩下的平分（Windows 比安卓宽，和订阅导入页同一排法） */
const DEVICE_OPTIONS = DEVICES.map((d) => ({ value: d, label: DEVICE_LABEL[d] }))
const DEVICE_SEG = 'flex w-full [&>button]:flex-auto'

function ImportPanel({ sub, url, naming, onAdded }: { sub: Subscription; url: string; naming: Naming; onAdded?: () => void }) {
  const [where, setWhere] = useState<Where>('here')
  return (
    <div data-slot="add-to-app" className="space-y-4 text-foreground">
      <Segmented label="添加到哪台设备" options={WHERE} value={where} onChange={setWhere} className={SEG} />
      {/* 两边都挂着（切回来时选过的设备、复制过的说明还在），只显示一边 */}
      {WHERE.map(({ value }) => (
        <div key={value} hidden={value !== where} className={cn('min-w-0 space-y-4', value === where && 'animate-enter')}>
          {value === 'here' ? <Here sub={sub} url={url} tail={naming.tail(sub)} onAdded={onAdded} /> : <Other sub={sub} url={url} />}
        </div>
      ))}
    </div>
  )
}

function Here({ sub, url, tail, onAdded }: { sub: Subscription; url: string; tail: string; onAdded?: () => void }) {
  const toast = useToast()
  const reportCopied = useReportLinkCopied()
  const [device, setDevice] = useState<Device>(() => detectDevice(navigator.userAgent, navigator.maxTouchPoints))
  const configured = useClientDownloads().data ?? []
  // 复制失败：上面只有尾号，把完整链接摊在「手动添加」下面让人自己选中复制
  const [failed, setFailed] = useState(false)

  async function copy(app?: string) {
    const ok = await copyText(url)
    if (ok) reportCopied(sub.id)
    else setFailed(true)
    toast(ok ? (app ? `已复制链接，打开 ${app}，在添加配置的地方粘贴` : '已复制链接，打开 App 粘贴就能添加') : '复制失败，完整链接在「手动添加」下面，长按选中后复制', ok ? 'ok' : 'danger')
  }

  const list = (dev: Device) => {
    const apps = [...CLIENTS[dev].top, ...CLIENTS[dev].rest]
    const extras = extraDownloads(configured, dev, apps.map((a) => a.name))
    const copyBtn = (name: string) => (
      <Btn {...appAction(false)} aria-label={`复制链接，到 ${name} 里粘贴`} onClick={() => void copy(name)}>
        复制
      </Btn>
    )
    return (
      <AppRows variant="plain" label="App">
        {apps.map((app, i) => {
          const link = appLink(app.name, url, sub.client_name, dev)
          return (
            <AppRow
              key={app.name}
              app={app}
              device={dev}
              download={appDownload(configured, dev, app.name)}
              action={
                link ? (
                  <Btn
                    {...appAction(i === 0)}
                    href={link}
                    aria-label={`添加到 ${app.name}`}
                    onClick={() => {
                      toast(`正在打开 ${app.name}，会添加「${sub.client_name}」`)
                      onAdded?.()
                    }}
                  >
                    添加
                  </Btn>
                ) : (
                  copyBtn(app.name)
                )
              }
            />
          )
        })}
        {extras.map((x) => (
          <AppRow key={x.name} app={{ name: x.name, note: '' }} device={dev} download={x.url} action={copyBtn(x.name)} />
        ))}
      </AppRows>
    )
  }

  return (
    <>
      <div>
        <LinkChip
          label="手动添加"
          code={`····${tail}`}
          action={
            // 字只有一行高：点击区撑到 40 高（条本身 50 高，不挪位）
            <button type="button" className="inline-flex! h-10! items-center!" onClick={() => void copy()}>
              复制
            </button>
          }
        />
        {/* 出在条下面：插在上面会把刚点的按钮推走 */}
        <Reveal open={failed} className="pt-3">
          <div className="rounded-xl bg-sunken px-4 py-3 text-label">
            <p className="my-0 text-muted-foreground">没能自动复制。长按下面的链接选中后复制，链接谁拿到谁能用，别发给别人：</p>
            <p className="my-0 pt-1 wrap-anywhere select-all">{url}</p>
          </div>
        </Reveal>
      </div>
      <div className="space-y-2">
        <Segmented label="这台设备的系统" options={DEVICE_OPTIONS} value={device} onChange={setDevice} className={DEVICE_SEG} />
        <div key={device} className="animate-enter">
          {list(device)}
        </div>
      </div>
    </>
  )
}

function Other({ sub, url }: { sub: Subscription; url: string }) {
  const toast = useToast()
  const reportCopied = useReportLinkCopied()
  const [device, setDevice] = useState<Device>(() => guessDeviceFromName(sub.label))
  const [copied, setCopied] = useState(false)
  // 复制失败时也把原文摊开（提示让人长按下面的文字）
  const [failed, setFailed] = useState(false)
  const downloads = useClientDownloads().data ?? []
  const app = CLIENTS[device].top[0]!.name
  const message = shareMessage(device, url, downloadFor(downloads, device, app))

  async function copy(again: boolean) {
    const ok = await copyText(message)
    if (ok) {
      setCopied(true)
      reportCopied(sub.id)
    } else setFailed(true)
    toast(ok ? (again ? '已复制这段话' : '已复制链接和说明') : '复制失败，请长按下面的文字手动复制', ok ? 'ok' : 'danger')
  }

  return (
    <>
      <Segmented
        label="对方的设备"
        options={DEVICE_OPTIONS}
        value={device}
        onChange={(d) => {
          setDevice(d)
          setCopied(false)
          setFailed(false)
        }}
        className={DEVICE_SEG}
      />
      <div>
        <Btn full tone={copied ? 'soft' : 'primary'} onClick={() => void copy(copied)}>
          {copied ? '再复制一次这段话' : '复制链接和说明，发给对方'}
        </Btn>
        {/* 复制后的原文出在按钮下面：插在上面会把刚点的按钮推走 */}
        <Reveal open={copied || failed} className="pt-3">
          <div className="rounded-xl bg-sunken px-4 py-3 text-label" id="share-msg">
            <p className="my-0 text-muted-foreground">{copied ? '已复制。' : '没能自动复制，长按选中下面的文字后复制。'}链接谁拿到谁能用，只发给对方本人：</p>
            <p className="my-0 pt-1 wrap-anywhere whitespace-pre-line">{message}</p>
          </div>
        </Reveal>
      </div>
      <More label="对方就在你旁边？让他扫码">
        <div className="flex flex-col items-center gap-3 pt-2 text-center">
          <QrCode value={url} label={`「${sub.client_name}」的链接二维码`} className="size-48 rounded-xl border border-border" />
          <p className={MUTED}>用对方设备的相机或 {app} 扫</p>
        </div>
      </More>
    </>
  )
}
