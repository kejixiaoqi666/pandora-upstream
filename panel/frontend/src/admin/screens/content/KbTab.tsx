import { useCallback, useEffect, useState } from 'react'
import { Add01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { newIdempotencyKey } from '../../../core/api'
import { failureText } from '../../../core/error-ref'
import { navigate, useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, ConfirmModal, Empty, FilterTabs, Menu, Modal, QueryView, Table, Tag, Toolbar, SearchField, IconClose, useToast } from '../../../ui'
import { BulkAction, BulkBar, EmptyArt, PageActions } from '../../kit'
import { runBulk } from '../users/rowActions'
import { kbArchivePlan, kbRowEntries, type KbRowKey } from './kbActions'
import { KbEditor } from './KbEditor'
import css from './kb.module.css'
import { articleRows, groupArticles, KIND_LABEL, knownCategories, PAGE_STATUS_LABEL, type Article } from './logic'
import { useContentPage, useContentPages, useFailure, useInvalidateContent } from './queries'
import { KINDS, pageArchived, type Kind } from './schemas'

const LIST_PATH = '/content/kb'

const STATUS_TONE = { draft: 'warn', published: 'neutral', archived: 'neutral' } as const

function isKind(v: string | null): v is Kind {
  return v !== null && (KINDS as readonly string[]).includes(v)
}

/** 列表地址上的 k / q：默认类型不写 k */
function listQuery(kind: Kind, q: string): Record<string, string> | undefined {
  const out: Record<string, string> = {}
  if (kind !== 'kb_article') out.k = kind
  const trimmed = q.trim()
  if (trimmed) out.q = trimmed
  return Object.keys(out).length > 0 ? out : undefined
}

export function KbTab({ rest }: { rest: string[] }) {
  const { query: urlQuery } = useHashLocation()
  const rawKind = urlQuery.get('k')
  const kind: Kind = isKind(rawKind) ? rawKind : 'kb_article'
  const q = urlQuery.get('q') ?? ''
  const pages = useContentPages(kind)
  const selected = rest[0] ?? null
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateContent()
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set())
  const [archiving, setArchiving] = useState<Article[] | null>(null)
  const [busy, setBusy] = useState(false)

  const setList = useCallback(
    (next: { kind?: Kind; q?: string }) => {
      const k = next.kind ?? kind
      const text = next.q ?? q
      const query = listQuery(k, text)
      // 换类型回到列表（开着的文章不属于新类型）；只改搜索时保留开着的弹窗
      const keep = selected && next.kind === undefined
      navigate(keep ? `${LIST_PATH}/${encodeURIComponent(selected)}` : LIST_PATH, { replace: true, query })
    },
    [kind, q, selected],
  )

  const open = (slug: string) => navigate(`${LIST_PATH}/${encodeURIComponent(slug)}`, { query: listQuery(kind, q) })
  const close = () => navigate(LIST_PATH, { replace: true, query: listQuery(kind, q) })
  const startNew = () => open('new')

  const archiveAll = async (rows: Article[]) => {
    setBusy(true)
    try {
      const outcome = await runBulk(
        rows,
        async (a) => {
          const p = a.published!
          await api.post(`v1/content-pages/${p.id}/archive`, pageArchived, { body: { expected_version: p.version }, idempotencyKey: newIdempotencyKey() })
        },
        (a) => a.latest.title,
        (e) => failureText(e, '失败'),
      )
      const parts = [`已归档 ${outcome.done} 篇`]
      if (outcome.failed.length > 0) parts.push(`失败 ${outcome.failed.length} 篇（${outcome.failed[0]!.label}：${outcome.failed[0]!.message}）`)
      toast(parts.join('，'), outcome.failed.length > 0 ? 'danger' : 'ok')
      setPicked(new Set())
      void invalidate('pages')
    } catch (e) {
      fail(e)
    } finally {
      setBusy(false)
      setArchiving(null)
    }
  }

  const runRow = (a: Article, key: KbRowKey) => {
    if (key === 'open') open(a.slug)
    else setArchiving([a])
  }

  return (
    <>
      <PageActions>
        <Button variant="primary" icon={Add01Icon} onClick={startNew}>
          新建文章
        </Button>
      </PageActions>
      <QueryView query={pages} rows={6} empty={null} isEmpty={() => false}>
        {(list) => {
          const articles = groupArticles(list)
          const rows = articleRows(articles, q)
          const current: Article | 'new' | null = selected === 'new' ? 'new' : selected ? (articles.find((a) => a.slug === selected) ?? null) : null
          return (
            <div className={css.page}>
              {picked.size > 0 ? (
                <BulkBar count={picked.size} onClear={() => setPicked(new Set())}>
                  <BulkAction
                    busy={busy}
                    disabled={kbArchivePlan(articles.filter((a) => picked.has(a.slug))).todo.length === 0}
                    onClick={() => setArchiving(kbArchivePlan(articles.filter((a) => picked.has(a.slug))).todo)}
                  >
                    批量归档
                  </BulkAction>
                </BulkBar>
              ) : null}
              <Toolbar>
                <SearchBox value={q} onChange={(text) => setList({ q: text })} />
                <FilterTabs
                  label="按类型筛选"
                  value={kind}
                  items={KINDS.map((k) => ({ value: k, label: KIND_LABEL[k] }))}
                  onChange={(k) => setList({ kind: k })}
                />
              </Toolbar>
              <Table
                boxed
                label="文章列表"
                rows={rows}
                rowKey={(a) => a.slug}
                rowClassName={(a) => (a.archived ? css.dimRow : undefined)}
                onRowClick={(a) => open(a.slug)}
                selection={{ selected: picked, onChange: (next) => setPicked(next as Set<string>) }}
                columns={[
                  {
                    key: 'title',
                    header: '标题',
                    render: (a) => (
                      <span className={css.titleCell}>
                        <span className={css.titleMain}>{a.latest.title}</span>
                        <span className={css.titleSlug}>{a.slug}</span>
                      </span>
                    ),
                  },
                  {
                    key: 'category',
                    header: '分类',
                    hideOnMobile: true,
                    width: '112px',
                    render: (a) => <span className={css.cat}>{a.latest.category?.trim() || '未分类'}</span>,
                  },
                  {
                    key: 'status',
                    header: '状态',
                    width: '72px',
                    render: (a) => <Tag tone={STATUS_TONE[a.latest.status]}>{PAGE_STATUS_LABEL[a.latest.status]}</Tag>,
                  },
                  {
                    key: 'version',
                    header: '版本',
                    width: '56px',
                    align: 'right',
                    render: (a) => <span className={css.ver}>v{a.latest.version}</span>,
                  },
                  {
                    key: 'actions',
                    header: '',
                    width: '56px',
                    align: 'right',
                    render: (a) => <KbMenu a={a} run={runRow} />,
                  },
                ]}
                empty={
                  articles.length === 0 ? (
                    <Empty bare icon={<EmptyArt module="content" />} title={`还没有${KIND_LABEL[kind]}`} description="点「新建文章」写第一篇。" />
                  ) : q.trim() ? (
                    <Empty bare title="没有匹配的文章" description="换个关键词，或清空搜索。" />
                  ) : (
                    <Empty bare title={`还没有${KIND_LABEL[kind]}`} />
                  )
                }
              />
              <ConfirmModal
                open={archiving !== null}
                title={archiving && archiving.length > 1 ? `归档 ${archiving.length} 篇文章？` : '归档文章？'}
                body="用户端不再展示，已有的版本记录都保留。想恢复时在文章里重新发布一个版本。"
                confirmLabel="归档"
                tone="danger"
                onConfirm={() => (archiving ? archiveAll(archiving) : undefined)}
                onCancel={() => setArchiving(null)}
              />
              {selected === null ? null : current === 'new' ? (
                <KbEditor key={`new:${kind}`} article={null} page={null} kind={kind} categories={knownCategories(articles)} takenSlugs={articles.map((a) => a.slug)} onClose={close} />
              ) : current ? (
                <KbArticleModal key={current.slug} article={current} categories={knownCategories(articles)} onClose={close} />
              ) : (
                <Modal
                  open
                  size={720}
                  title="文章"
                  onClose={close}
                  headExtra={
                    <Button variant="text" size="sm" aria-label="关闭" onClick={close}>
                      <IconClose />
                    </Button>
                  }
                >
                  <Empty bare title="文章不存在或已删除" />
                </Modal>
              )}
            </div>
          )
        }}
      </QueryView>
    </>
  )
}

/** 已有文章：先拉最新版全文再进编辑弹窗 */
function KbArticleModal({ article, categories, onClose }: { article: Article; categories: readonly string[]; onClose: () => void }) {
  const latest = useContentPage(article.latest.id, article.slug)
  if (latest.data) {
    return <KbEditor article={article} page={latest.data} kind={article.latest.kind} categories={categories} takenSlugs={[]} onClose={onClose} />
  }
  return (
    <Modal
      open
      size={720}
      divided
      title="编辑文章"
      onClose={onClose}
      headExtra={
        <Button variant="text" size="sm" aria-label="关闭" onClick={onClose}>
          <IconClose />
        </Button>
      }
    >
      <QueryView query={latest} rows={6} empty={null}>
        {() => null}
      </QueryView>
    </Modal>
  )
}

/** 搜索框：输入 300ms 后才回写地址 */
function SearchBox({ value, onChange }: { value: string; onChange: (q: string) => void }) {
  const [text, setText] = useState(value)
  const [synced, setSynced] = useState(value)
  if (value !== synced) {
    setSynced(value)
    setText(value)
  }
  useEffect(() => {
    if (text === value) return
    const timer = setTimeout(() => onChange(text), 300)
    return () => clearTimeout(timer)
  }, [text, value, onChange])
  return <SearchField value={text} onChange={(e) => setText(e.target.value)} placeholder="标题或标识" aria-label="搜索文章" width={240} />
}

/** 行末「⋯」：点它不进详情（点击与按键都拦在这一格里） */
function KbMenu({ a, run }: { a: Article; run: (a: Article, key: KbRowKey) => void }) {
  return (
    <span onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
      <Menu
        label={`${a.latest.title} 的操作`}
        triggerLabel={`${a.latest.title} 的操作`}
        triggerClassName={css.menuTrigger}
        trigger={<span aria-hidden="true">⋯</span>}
        align="end"
        entries={kbRowEntries(a).flatMap((e) => [
          ...(e.separator ? [{ kind: 'separator' as const, key: `sep-${e.key}` }] : []),
          { kind: 'item' as const, key: e.key, label: e.label, danger: e.danger, disabled: e.reason !== null, hint: e.reason ?? undefined, onSelect: () => run(a, e.key) },
        ])}
      />
    </span>
  )
}
