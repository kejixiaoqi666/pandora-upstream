import { Btn } from '../../kit'
import { appIcon } from '../../import/AppRow'
import { appDownload, appInfo, intelMacUrl } from '../common/apps'
import { thisDevice } from '../common/app-update'
import { DEVICE_LABEL, type Device } from '../common/clients'
import { useClientDownloads } from '../common/downloads'
import { tutorialTitle, type Tutorial } from './tutorials'
import { VideoGuide } from './VideoGuide'
import { ARTICLE, BackToList, StillStuck } from './UpdateGuide'

// App 教程（tutorials.ts）：开头下载，接着录好的操作视频与每一步的文字（VideoGuide.tsx）。

export function TutorialGuide({ tutorial: t }: { tutorial: Tutorial }) {
  const icon = appIcon(t.app)
  return (
    <article data-slot="help-article" data-tutorial={t.id} className={ARTICLE}>
      <BackToList />
      <header className="flex items-center gap-3">
        {icon && <img src={icon} alt="" className="size-12 shrink-0 rounded-[12px] shadow-[0_0_0_1px_var(--border)]" />}
        <div className="min-w-0">
          <h2 className="text-heading">{tutorialTitle(t)}</h2>
          <p className="mt-0.5 text-label text-muted-foreground">{t.intro}</p>
        </div>
      </header>

      <Downloads tutorial={t} />

      <VideoGuide video={t.video} steps={t.steps} />

      <StillStuck />
    </article>
  )
}

/** 下载：每个系统一个按钮，这台设备排第一个，地址照 apps.ts 的 appDownload 取；Mac 另给 Intel 芯片的包，有发布页的另给发布页 */
function Downloads({ tutorial: t }: { tutorial: Tutorial }) {
  const configured = useClientDownloads().data ?? []
  const here = thisDevice()
  const devices = [...t.devices].sort((a, b) => Number(b === here) - Number(a === here))
  const links = devices.flatMap((d: Device) => {
    const url = appDownload(configured, d, t.app)
    return url ? [{ device: d, url, intel: intelMacUrl(d, t.app) }] : []
  })
  const releases = appInfo(t.app)?.releases
  if (links.length === 0) return null
  return (
    <section aria-label={`下载 ${t.name}`} className="mt-5">
      <div className="flex flex-wrap items-center gap-2">
        {links.map((l, i) => (
          <Btn key={l.device} size="sm" tone={i === 0 ? 'primary' : 'soft'} href={l.url} target="_blank" rel="noopener noreferrer">
            {t.devices.length > 1 ? `下载 ${DEVICE_LABEL[l.device]} 版` : `下载 ${t.name}`}
          </Btn>
        ))}
        {links.map(
          (l) =>
            l.intel && (
              <a key={`${l.device}-intel`} href={l.intel} target="_blank" rel="noopener noreferrer" className="px-1 text-label font-semibold text-brand-ink no-underline">
                Intel 芯片的 Mac ›
              </a>
            ),
        )}
        {releases && (
          <a href={releases} target="_blank" rel="noopener noreferrer" className="px-1 text-label font-semibold text-brand-ink no-underline">
            发布页 ›
          </a>
        )}
      </div>
      <p className="mt-2.5 text-label text-muted-foreground">{t.installNote}</p>
    </section>
  )
}
