import { type KeyboardEvent, type ReactNode } from 'react'
import { cn } from '@/lib/utils'
import { href, navigate } from '../../../core/router'
import { Icon } from '../../kit'
import { APP_UPDATE, guideApps, PROFILE_NAME_HINT, UPDATE_FALLBACK, UPDATE_GUIDE_PARAM, thisDevice, type GuideText } from '../common/app-update'
import { DEVICE_SAY, DEVICES, type Device } from '../common/clients'

/** 目录里的一行；选中是灰底加粗。手机上目录单独一屏，宽屏默认选中的第一篇不高亮，行高给足手指 */
export const TOC_ROW =
  'flex min-h-12 items-center gap-2 rounded-xl px-3 py-2 text-body text-foreground no-underline outline-none transition-colors hover:bg-foreground/[0.04] focus-visible:inset-ring-2 focus-visible:inset-ring-ring min-[960px]:min-h-10 min-[960px]:text-label min-[960px]:aria-[current]:bg-foreground/[0.06] min-[960px]:aria-[current]:font-semibold'

/** 文章卡与指南卡：页面上各自的唯一 <article> */
export const ARTICLE = 'animate-enter rounded-[22px] bg-card p-5 shadow-[var(--lift)] min-[960px]:p-8'

const LINK = 'rounded font-semibold text-brand-ink no-underline outline-none focus-visible:ring-3 focus-visible:ring-ring/50'

export function BackToList() {
  return (
    <a className={cn(LINK, 'mb-4 inline-flex text-label min-[960px]:hidden')} href={href('/help')}>
      ‹ 全部文章
    </a>
  )
}

const GUIDE_ROW = '节点不对？在 App 里更新'
const GUIDE_TITLE = '在 App 里点一次「更新」'

/** 搜索时比的文字：目录行、标题与文末两行小注（各 App 的三步要先选 App 才看得到，不算） */
export const UPDATE_GUIDE_TEXT = [GUIDE_ROW, GUIDE_TITLE, PROFILE_NAME_HINT, UPDATE_FALLBACK].join('\n')

/** 目录最上面：置顶一行，链到当前设备的内置「在 App 里点一次更新」；行名自带什么时候用，不另写说明 */
export function UpdateGuideToc({ current }: { current: Device | null }) {
  return (
    <a
      data-slot="guide-row"
      className={cn(TOC_ROW, 'font-semibold')}
      href={href('/help', { [UPDATE_GUIDE_PARAM]: current ?? thisDevice() })}
      aria-current={current ? 'page' : undefined}
    >
      <Icon name="reset" size={18} className="shrink-0 text-brand-ink" />
      <span className="min-w-0 flex-1">{GUIDE_ROW}</span>
      <Icon name="chev" size={16} className="shrink-0 text-muted-foreground min-[960px]:hidden" />
    </a>
  )
}

/** 文末退路：文章与指南同一条，一行文字链接 */
export function StillStuck() {
  return (
    <p className="mt-8 text-label text-muted-foreground">
      仍未解决？
      <a className={cn(LINK, 'ml-1')} href={href('/tickets/new')}>
        提交工单 ›
      </a>
    </p>
  )
}

/** 地址里的 App；没有或这台设备上没有这个 App 时用推荐的第一个 */
export function guideApp(device: Device, raw: string | null): string {
  const apps = guideApps(device).filter((a) => APP_UPDATE[a])
  return apps.find((a) => a === raw) ?? apps[0]!
}

/** 一组胶囊单选：放不下就折行，全部露出；左右方向键换项并聚焦（radio 组的惯例） */
function Pills({ label, options, value, onChange }: { label: string; options: readonly { value: string; label: string }[]; value: string; onChange: (value: string) => void }) {
  function onKeyDown(e: KeyboardEvent<HTMLDivElement>) {
    const step = e.key === 'ArrowRight' || e.key === 'ArrowDown' ? 1 : e.key === 'ArrowLeft' || e.key === 'ArrowUp' ? -1 : 0
    if (!step) return
    e.preventDefault()
    const next = (options.findIndex((o) => o.value === value) + step + options.length) % options.length
    onChange(options[next]!.value)
    e.currentTarget.querySelectorAll<HTMLButtonElement>('[role="radio"]')[next]?.focus()
  }
  return (
    <div>
      <div className="mb-2 text-label text-muted-foreground" aria-hidden="true">
        {label}
      </div>
      <div role="radiogroup" aria-label={label} className="flex flex-wrap gap-2" onKeyDown={onKeyDown}>
        {options.map((o) => (
          <button
            key={o.value}
            type="button"
            role="radio"
            aria-checked={o.value === value}
            tabIndex={o.value === value ? 0 : -1}
            onClick={() => onChange(o.value)}
            className="h-9 cursor-pointer rounded-xl bg-foreground/[0.06] px-3.5 text-label font-medium text-foreground outline-none transition-colors hover:bg-foreground/[0.1] focus-visible:ring-3 focus-visible:ring-ring/50 aria-checked:bg-foreground aria-checked:text-background"
          >
            {o.label}
          </button>
        ))}
      </div>
    </div>
  )
}

/**
 * 内置说明（不是后台写的文章）：先选设备和 App，再只看这一个 App 的三步——在哪个页面、点哪个按钮、看到什么算成功，
 * 末尾给退路（先选一个再往下看，参考 Evernote 的单选引导）。完成页与换新链接页「点一次更新」旁边链接到这里。
 * 页面上唯一的 <article>（浏览器测试靠它找 level 3 标题，所以 h3 只放 App 名）。
 */
export function UpdateGuide({ device, app }: { device: Device; app: string }) {
  const steps = APP_UPDATE[app]!
  // 同一篇里每个带说明的按钮只在第一次出现时补那半句
  const explained = new Set<string>()
  const go = (query: Record<string, string>) => navigate('/help', { query, replace: true })

  return (
    <article data-slot="help-article" data-guide={device} className={ARTICLE}>
      <BackToList />
      <h2 className="text-heading">{GUIDE_TITLE}</h2>
      <div className="mt-5 flex flex-col gap-4">
        <Pills label="你的设备" value={device} options={DEVICES.map((d) => ({ value: d, label: DEVICE_SAY[d] }))} onChange={(d) => go({ [UPDATE_GUIDE_PARAM]: d })} />
        <Pills
          label="你用的 App"
          value={app}
          options={guideApps(device).flatMap((a) => (APP_UPDATE[a] ? [{ value: a, label: a }] : []))}
          onChange={(a) => go({ [UPDATE_GUIDE_PARAM]: device, app: a })}
        />
      </div>
      <section key={app} className="mt-6 animate-enter border-t border-border pt-6">
        <h3 className="text-body font-semibold">{app}</h3>
        <ol className="mt-4 flex flex-col gap-4">
          <Step mark="1">
            <GuideLine text={steps.where} explained={explained} />
          </Step>
          <Step mark="2">
            <GuideLine text={steps.tap} explained={explained} />
          </Step>
          {/* 最后一步是「看到什么算成功」：打勾代替编号 */}
          <Step mark={<Icon name="check" size={14} />}>
            <GuideLine text={steps.ok} explained={explained} />
          </Step>
        </ol>
      </section>
      <div className="mt-6 flex max-w-[640px] flex-col gap-2 rounded-xl bg-foreground/[0.04] px-4 py-3 text-label text-muted-foreground">
        <p>{PROFILE_NAME_HINT}</p>
        <p>{UPDATE_FALLBACK}</p>
      </div>
      <StillStuck />
    </article>
  )
}

function Step({ mark, children }: { mark: ReactNode; children: ReactNode }) {
  return (
    <li className="flex gap-3 text-body wrap-anywhere">
      <span aria-hidden="true" className="mt-px grid size-6 shrink-0 place-items-center rounded-full bg-foreground/[0.08] text-label font-semibold tabular-nums">
        {mark}
      </span>
      <span className="min-w-0 flex-1">{children}</span>
    </li>
  )
}

/**
 * 一步的文字：App 自己的按钮名、页面名照它的中文界面原样写，做成按钮样式（用户 10-08 定的例外）；
 * 带说明的按钮在这一篇里第一次出现时，后面补半句「（就是更新你添加的那条链接）」
 */
function GuideLine({ text, explained }: { text: GuideText; explained: Set<string> }) {
  if (typeof text === 'string') return <>{text}</>
  return (
    <>
      {text.map((part, i) => {
        if (typeof part === 'string') return <span key={i}>{part}</span>
        const note = part.note && !explained.has(part.button) ? part.note : null
        if (note) explained.add(part.button)
        return (
          <span key={i}>
            <kbd className="mx-1 inline-block rounded-md bg-card px-2 font-sans text-label font-semibold whitespace-nowrap shadow-[0_0_0_1px_var(--border-strong),0_2px_0_var(--border)]">{part.button}</kbd>
            {note && `（${note}）`}
          </span>
        )
      })}
    </>
  )
}
