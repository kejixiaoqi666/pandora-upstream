import { useEffect, useState } from 'react'
import { isApiError } from '../../../core/api'
import { href, useHashLocation } from '../../../core/router'
import { Empty, QueryView } from '../../../ui'
import { Btn, Icon } from '../../kit'
import { parseGuideDevice, thisDevice, UPDATE_GUIDE_PARAM } from '../common/app-update'
import type { CustomerScreenProps } from '../index'
import { useHelpPage, useHelpPages, type ContentPage } from './api'
import css from './Help.module.css'
import { articleBlocks, helpGroups, SEARCH_MAX } from './model'
import { StillStuck, UpdateGuide, UpdateGuideToc } from './UpdateGuide'

const SEARCH_DEBOUNCE_MS = 300

export default function Help({ rest }: CustomerScreenProps) {
  const routeSlug = rest[0] ?? null
  // 内置的「在 App 里点一次更新」：#/help?update=<设备>（走查询参数，不占后台文章 slug 的路径）
  const { query } = useHashLocation()
  const guideRaw = routeSlug === null ? query.get(UPDATE_GUIDE_PARAM) : null
  const guide = guideRaw === null ? null : parseGuideDevice(guideRaw, thisDevice())
  const [input, setInput] = useState('')
  const q = useDebounced(input.trim(), SEARCH_DEBOUNCE_MS)
  const pages = useHelpPages(q)
  const groups = pages.data ? helpGroups(pages.data) : []
  // 宽屏没指定文章时右列显示目录第一篇；搜索时即第一条命中
  const slug = guide ? null : (routeSlug ?? groups[0]?.items[0]?.slug ?? null)

  return (
    <div className={css.hp} data-view={routeSlug || guide ? 'article' : 'list'}>
      <div className={css.side}>
        <label className={css.search}>
          <Icon name="search" size={18} className={css.searchIcon} />
          <input
            type="search"
            aria-label="搜索帮助文章"
            placeholder="搜索帮助文章"
            maxLength={SEARCH_MAX}
            value={input}
            onChange={(e) => setInput(e.target.value)}
          />
        </label>
        <nav className={css.nav} aria-label="帮助文章">
          <UpdateGuideToc current={guide} />
          <QueryView
            query={pages}
            rows={4}
            isEmpty={(d) => helpGroups(d).length === 0}
            empty={
              <div className={css.empty}>
                <b>{q ? '没有找到相关文章' : '暂时没有文章'}</b>
                <Btn size="sm" href={href('/tickets/new')}>
                  提交工单
                </Btn>
              </div>
            }
          >
            {() =>
              groups.map((g) => (
                <section key={g.category} className={css.group}>
                  <h3 className={css.groupTitle}>{g.category}</h3>
                  <ul className={css.items}>
                    {g.items.map((p) => (
                      <li key={p.slug}>
                        <a className={css.item} href={href(`/help/${p.slug}`)} aria-current={p.slug === slug ? 'page' : undefined}>
                          <span>{p.title}</span>
                          <Icon name="chev" size={16} className={css.chev} />
                        </a>
                      </li>
                    ))}
                  </ul>
                </section>
              ))
            }
          </QueryView>
        </nav>
      </div>
      <div className={css.main}>
        {guide ? <UpdateGuide device={guide} /> : slug && <Article slug={slug} />}
      </div>
    </div>
  )
}

// ---------------------------------------------------------------------------
// 文章卡：页面上唯一的 <article>（浏览器测试靠它数卡片）；「‹ 全部文章」只在手机显示
// ---------------------------------------------------------------------------
function Article({ slug }: { slug: string }) {
  const page = useHelpPage(slug)
  const back = (
    <a className={css.back} href={href('/help')}>
      ‹ 全部文章
    </a>
  )
  if (isApiError(page.error, 'not_found')) {
    return (
      <article className={css.ha}>
        {back}
        <Empty bare title="这篇文章不存在或已下线" action={<NewTicketButton />} />
      </article>
    )
  }
  return (
    <article className={css.ha}>
      {back}
      <QueryView query={page} rows={5} isEmpty={() => false} empty={null}>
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
      <h2 className={css.title}>{page.title}</h2>
      {blocks.length === 0 ? (
        page.summary ? (
          <p className={css.p}>{page.summary}</p>
        ) : null
      ) : (
        blocks.map((b, i) =>
          b.kind === 'heading' ? (
            <h3 key={i} className={css.h3}>
              {b.text}
            </h3>
          ) : (
            <p key={i} className={css.p}>
              {b.text}
            </p>
          ),
        )
      )}
      <StillStuck />
    </>
  )
}

function useDebounced<T>(value: T, ms: number): T {
  const [settled, setSettled] = useState(value)
  useEffect(() => {
    const timer = setTimeout(() => setSettled(value), ms)
    return () => clearTimeout(timer)
  }, [value, ms])
  return settled
}
