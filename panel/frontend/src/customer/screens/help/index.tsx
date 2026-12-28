import { useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { href, navigate, useHashLocation } from '../../../core/router'
import { useDebounced } from '../../../core/useDebounced'
import { SkeletonOf } from '@/components/ui/skeleton-of'
import { cn } from '@/lib/utils'
import { Empty, QueryView } from '../../../ui'
import { Btn, Icon } from '../../kit'
import { parseGuideDevice, thisDevice, UPDATE_GUIDE_PARAM } from '../common/app-update'
import type { CustomerScreenProps } from '../index'
import { useHelpPage, useHelpPages, type ContentPage } from './queries'
import { articleBlocks, helpGroups, SEARCH_MAX, searchHit } from './logic'
import { ARTICLE, BackToList, guideApp, StillStuck, TOC_ROW, UPDATE_GUIDE_TEXT, UpdateGuide, UpdateGuideToc } from './UpdateGuide'
import { TutorialGuide } from './Tutorial'
import { parseTutorial, tutorialFor, tutorialText, TUTORIAL_PARAM, TUTORIALS, type Tutorial, type TutorialId } from './tutorials'

const SEARCH_DEBOUNCE_MS = 300

export default function Help({ rest }: CustomerScreenProps) {
  const routeSlug = rest[0] ?? null
  // 内置的「在 App 里点一次更新」：#/help?update=<设备>（走查询参数，不占后台文章 slug 的路径）
  const { query } = useHashLocation()
  const guideRaw = routeSlug === null ? query.get(UPDATE_GUIDE_PARAM) : null
  const guide = guideRaw === null ? null : parseGuideDevice(guideRaw, thisDevice())
  // 内置的 App 教程：#/help?tutorial=<代号>；宽屏什么都没指定时右列放这台设备首推 App 的那一篇
  const picked = routeSlug === null && guide === null ? parseTutorial(query.get(TUTORIAL_PARAM)) : null
  const [input, setInput] = useState('')
  const q = useDebounced(input.trim(), SEARCH_DEBOUNCE_MS)
  const searching = q !== ''
  // 内置的更新指南与教程在前端比，后台文章交给后端 q（要比正文）；目录只列命中的
  const guideHit = !searching || searchHit(UPDATE_GUIDE_TEXT, q)
  const tutorials = searching ? TUTORIALS.filter((t) => searchHit(tutorialText(t), q)) : TUTORIALS
  const pages = useHelpPages(q)
  const groups = pages.data ? helpGroups(pages.data) : []
  const reading = routeSlug !== null || guide !== null || picked !== null
  // 搜索时右列放目录里排第一的命中（更新指南、教程、后台文章，与目录同一顺序）；都没命中就空着
  const searchGuide = !reading && searching && guideHit ? thisDevice() : null
  const shownGuide = guide ?? searchGuide
  const searchTutorial = !reading && searching && !searchGuide ? (tutorials[0] ?? null) : null
  const slug = shownGuide || picked || searchTutorial ? null : (routeSlug ?? (searching ? (groups[0]?.items[0]?.slug ?? null) : null))
  // 默认教程只在框里没字时放：刚打下第一个字、搜索还没发出去的那一下，右列不闪一下默认那篇
  const tutorial = shownGuide || slug ? null : (picked ?? searchTutorial ?? (input.trim() ? null : tutorialFor(thisDevice())))
  const noBuiltinHit = !guideHit && tutorials.length === 0

  return (
    // 宽屏左目录右文章；手机目录与文章分两屏
    <div data-slot="help" data-view={reading ? 'article' : 'list'} className="grid items-start gap-6 min-[960px]:grid-cols-[300px_minmax(0,1fr)]">
      <div className={cn('flex min-w-0 flex-col gap-3 min-[960px]:sticky min-[960px]:top-10', reading && 'max-[959px]:hidden')}>
        <label className="relative block">
          <Icon name="search" size={18} className="pointer-events-none absolute top-1/2 left-3.5 -translate-y-1/2 text-muted-foreground" />
          <input
            type="search"
            aria-label="搜索帮助文章"
            placeholder="搜索帮助文章"
            maxLength={SEARCH_MAX}
            value={input}
            onChange={(e) => {
              setInput(e.target.value)
              // 改了搜索词就不再钉着先前点开的那篇：右列跟着新的命中走，搜完再点哪条照样打开哪条
              if (reading) navigate('/help', { replace: true })
            }}
            className="h-11.5 w-full rounded-xl bg-card pr-3 pl-10.5 text-body text-foreground inset-ring inset-ring-border outline-none transition-shadow placeholder:text-muted-foreground hover:inset-ring-border-strong focus:inset-ring-[1.5px] focus:inset-ring-ring"
          />
        </label>
        {/* 搜索时置顶那一行可能没命中：排第一的分组不再留组间的空 */}
        <nav
          aria-label="帮助文章"
          className="flex flex-col rounded-[20px] bg-card p-2 shadow-[var(--lift)] [&>div:first-child>section:first-child]:mt-0 [&>section:first-child]:mt-0"
        >
          {guideHit && <UpdateGuideToc current={shownGuide} />}
          {tutorials.length > 0 && <TutorialToc tutorials={tutorials} current={(picked ?? searchTutorial)?.id ?? null} />}
          {pages.isPending ? (
            <SkeletonOf label="文章目录加载中">
              <Toc groups={[{ category: '分类', items: ['第一篇文章的标题', '第二篇', '第三篇文章标题'].map((title) => ({ slug: title, title })) }]} current={null} />
            </SkeletonOf>
          ) : (
            <QueryView
              query={pages}
              isEmpty={(d) => helpGroups(d).length === 0}
              empty={
                // 没有后台文章时目录里还有内置的几篇，只有搜索连它们也没命中才说
                searching && noBuiltinHit ? (
                  <div className="flex flex-col items-center gap-3 px-4 py-6">
                    <b className="text-label font-semibold">没有找到相关文章</b>
                    <Btn size="sm" href={href('/tickets/new')}>
                      提交工单
                    </Btn>
                  </div>
                ) : null
              }
            >
              {() => <Toc groups={groups} current={slug} />}
            </QueryView>
          )}
        </nav>
      </div>
      <div className={cn('min-w-0', !reading && 'max-[959px]:hidden')}>
        {shownGuide ? (
          <UpdateGuide device={shownGuide} app={guideApp(shownGuide, query.get('app'))} />
        ) : tutorial ? (
          <TutorialGuide key={tutorial.id} tutorial={tutorial} />
        ) : (
          slug && <Article key={slug} slug={slug} />
        )}
      </div>
    </div>
  )
}

/** 目录里置顶的「App 教程」一组：每个平台首推的那一个；搜索时只列命中的 */
function TutorialToc({ tutorials, current }: { tutorials: readonly Tutorial[]; current: TutorialId | null }) {
  return (
    <section className="mt-4">
      <h3 className="px-3 pt-2 pb-1 text-label font-normal text-muted-foreground">上手教程</h3>
      <ul>
        {tutorials.map((t) => (
          <li key={t.id}>
            <a className={TOC_ROW} href={href('/help', { [TUTORIAL_PARAM]: t.id })} aria-current={t.id === current ? 'page' : undefined}>
              <span className="min-w-0 flex-1">{t.label}</span>
              <Icon name="chev" size={16} className="shrink-0 text-muted-foreground min-[960px]:hidden" />
            </a>
          </li>
        ))}
      </ul>
    </section>
  )
}

/** 目录：按分类分组，组间只靠留白 */
function Toc({ groups, current }: { groups: { category: string; items: { slug: string; title: string }[] }[]; current: string | null }) {
  return (
    <div className="animate-enter">
      {groups.map((g) => (
        <section key={g.category} className="mt-4">
          <h3 className="px-3 pt-2 pb-1 text-label font-normal text-muted-foreground">{g.category}</h3>
          <ul>
            {g.items.map((p) => (
              <li key={p.slug}>
                <a className={TOC_ROW} href={href(`/help/${p.slug}`)} aria-current={p.slug === current ? 'page' : undefined}>
                  <span className="min-w-0 flex-1 wrap-anywhere">{p.title}</span>
                  <Icon name="chev" size={16} className="shrink-0 text-muted-foreground min-[960px]:hidden" />
                </a>
              </li>
            ))}
          </ul>
        </section>
      ))}
    </div>
  )
}

// ---------------------------------------------------------------------------
// 文章卡：页面上唯一的 <article>（浏览器测试靠它数卡片）；「‹ 全部文章」只在手机显示
// ---------------------------------------------------------------------------
function Article({ slug }: { slug: string }) {
  const page = useHelpPage(slug)
  if (isApiError(page.error, 'not_found')) {
    return (
      <article data-slot="help-article" className={ARTICLE}>
        <BackToList />
        <Empty bare title="这篇文章不存在或已下线" action={<NewTicketButton />} />
      </article>
    )
  }
  return (
    <article data-slot="help-article" className={ARTICLE}>
      <BackToList />
      <QueryView query={page} rows={5} shape="detail" isEmpty={() => false} empty={null}>
        {(p) => <ArticleBody page={p} />}
      </QueryView>
    </article>
  )
}

function NewTicketButton() {
  return (
    <Btn size="sm" href={href('/tickets/new')}>
      提交工单
    </Btn>
  )
}

function ArticleBody({ page }: { page: ContentPage & { body: string } }) {
  const blocks = articleBlocks(page.body)

  // 外层已经是 <article>，这里只画正文；正文为空时退回 summary
  return (
    <>
      <h2 className="text-heading wrap-anywhere">{page.title}</h2>
      {blocks.length === 0 ? (
        page.summary ? (
          <p className="mt-3 max-w-[640px] text-body whitespace-pre-line text-pretty wrap-anywhere">{page.summary}</p>
        ) : null
      ) : (
        blocks.map((b, i) =>
          b.kind === 'heading' ? (
            <h3 key={i} className="mt-6 text-body font-semibold wrap-anywhere">
              {b.text}
            </h3>
          ) : (
            <p key={i} className="mt-3 max-w-[640px] text-body whitespace-pre-line text-pretty wrap-anywhere">
              {b.text}
            </p>
          ),
        )
      )}
      <StillStuck />
    </>
  )
}
