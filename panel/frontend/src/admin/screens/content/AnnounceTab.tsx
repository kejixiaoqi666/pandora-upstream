import { useState } from 'react'
import { Add01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { newIdempotencyKey } from '../../../core/api'
import { failureText } from '../../../core/error-ref'
import { navigate, useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, ConfirmModal, Empty, FilterTabs, IconClose, Menu, Modal, QueryView, Table, Tag, Toolbar, useToast } from '../../../ui'
import { BulkAction, BulkBar, EmptyArt, PageActions } from '../../kit'
import { runBulk } from '../users/row-actions'
import { announcementCopyForm, announcementRowEntries, announcementWithdrawPlan, type AnnouncementRowKey } from './announce-actions'
import { AnnounceEditor } from './AnnounceEditor'
import css from './announce.module.css'
import { ANN_STATUS, annFilterItems, annTargetLabel, annWhen, isAnnFilter, SEVERITY, visibleAnns, type AnnFilter, type AnnForm } from './logic'
import { useAnnouncements, useFailure, useInvalidateContent } from './queries'
import { annWithdrawn, type Announcement, type Severity } from './schemas'

/** 列表路径：筛选放在 ?f= 上，all 不写进地址 */
const LIST_PATH = '/content/announce'

/** 级别文字的颜色类（普通灰、提示 info、注意 warn、重要 danger） */
const SEV_CLASS: Record<Severity, string | undefined> = { info: css.sev_info, notice: css.sev_notice, warning: css.sev_warning, critical: css.sev_critical }

export function AnnounceTab({ rest }: { rest: string[] }) {
  const query = useAnnouncements()
  const { query: urlQuery } = useHashLocation()
  // 地址上的筛选；没有或不认识就是全部
  const raw = urlQuery.get('f')
  const filter: AnnFilter = isAnnFilter(raw) ? raw : 'all'
  // 「复制为新公告」的预填；每次复制换一个 seed，让新建弹窗重新挂载
  const [draft, setDraft] = useState<{ seed: number; form: AnnForm | null }>({ seed: 0, form: null })
  const selected = rest[0] ?? null
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateContent()
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set())
  // 待确认撤回的公告（行菜单一条、批量多条）
  const [withdrawing, setWithdrawing] = useState<Announcement[] | null>(null)
  const [busy, setBusy] = useState(false)

  /** 当前筛选的地址值：all 不写进地址 */
  const fQuery = filter === 'all' ? undefined : { f: filter }
  const setFilter = (next: AnnFilter) => {
    // 开着弹窗切筛选也只回到列表路径
    navigate(LIST_PATH, { replace: true, query: next === 'all' ? undefined : { f: next } })
  }
  const open = (id: string) => navigate(`${LIST_PATH}/${id}`, { query: fQuery })
  const close = () => navigate(LIST_PATH, { query: fQuery })
  const startNew = (form: AnnForm | null) => {
    setDraft((d) => ({ seed: d.seed + 1, form }))
    open('new')
  }

  const withdrawAll = async (rows: Announcement[]) => {
    setBusy(true)
    try {
      const outcome = await runBulk(
        rows,
        async (a) => {
          await api.post(`v1/announcements/${a.id}/withdraw`, annWithdrawn, { body: { expected_version: a.version }, idempotencyKey: newIdempotencyKey() })
        },
        (a) => a.title,
        (e) => failureText(e, '失败'),
      )
      const parts = [`已撤回 ${outcome.done} 条`]
      if (outcome.failed.length > 0) parts.push(`失败 ${outcome.failed.length} 条（${outcome.failed[0]!.label}：${outcome.failed[0]!.message}）`)
      toast(parts.join('，'), outcome.failed.length > 0 ? 'danger' : 'ok')
      setPicked(new Set())
      void invalidate('announcements')
    } catch (e) {
      fail(e)
    } finally {
      setBusy(false)
      setWithdrawing(null)
    }
  }

  const runRow = (a: Announcement, key: AnnouncementRowKey) => {
    if (key === 'edit') open(a.id)
    else if (key === 'copy') startNew(announcementCopyForm(a))
    else setWithdrawing([a])
  }

  return (
    <>
      <PageActions>
        <Button variant="primary" icon={Add01Icon} onClick={() => startNew(null)}>
          新建公告
        </Button>
      </PageActions>
      <QueryView query={query} rows={5} empty={null}>
        {(data) => {
          const list = data.announcements
          const current: Announcement | 'new' | null = selected === 'new' ? 'new' : (list.find((a) => a.id === selected) ?? null)
          return (
            <div className={css.page}>
              {picked.size > 0 ? (
                <BulkBar count={picked.size} onClear={() => setPicked(new Set())}>
                  <BulkAction busy={busy} disabled={announcementWithdrawPlan(list.filter((a) => picked.has(a.id))).todo.length === 0} onClick={() => setWithdrawing(announcementWithdrawPlan(list.filter((a) => picked.has(a.id))).todo)}>
                    批量撤回
                  </BulkAction>
                </BulkBar>
              ) : (
                <Toolbar>
                  <FilterTabs label="按状态筛选" items={annFilterItems(list)} value={filter} onChange={(f) => { setPicked(new Set()); setFilter(f) }} />
                </Toolbar>
              )}
              <Table
                boxed
                label="公告列表"
                rows={visibleAnns(list, filter)}
                rowKey={(a) => a.id}
                rowClassName={(a) => (a.status === 'withdrawn' ? css.dimRow : undefined)}
                onRowClick={(a) => open(a.id)}
                selection={{ selected: picked, onChange: (next) => setPicked(next as Set<string>) }}
                columns={[
                  {
                    key: 'title',
                    header: '标题',
                    render: (a) => (
                      <span className={css.annTitle}>
                        {a.pinned && <Tag tone="neutral">置顶</Tag>}
                        <span className={css.annTitleText}>{a.title}</span>
                      </span>
                    ),
                  },
                  {
                    key: 'status',
                    header: '状态',
                    width: '72px',
                    render: (a) => (
                      <Tag tone={ANN_STATUS[a.status].tone}>{ANN_STATUS[a.status].label}</Tag>
                    ),
                  },
                  {
                    key: 'severity',
                    header: '级别',
                    hideOnMobile: true,
                    width: '64px',
                    render: (a) => <span className={SEV_CLASS[a.severity]}>{SEVERITY[a.severity].label}</span>,
                  },
                  {
                    key: 'target',
                    header: '可见范围',
                    hideOnMobile: true,
                    width: '104px',
                    render: (a) => <span className={css.target}>{annTargetLabel(a)}</span>,
                  },
                  {
                    key: 'when',
                    header: '时间',
                    hideOnMobile: true,
                    width: '112px',
                    align: 'right',
                    render: (a) => <span className={css.when}>{annWhen(a)}</span>,
                  },
                  {
                    key: 'actions',
                    header: '',
                    width: '56px',
                    align: 'right',
                    render: (a) => <AnnounceMenu a={a} run={runRow} />,
                  },
                ]}
                empty={
                  list.length === 0 ? (
                    <Empty bare icon={<EmptyArt module="content" />} title="还没有公告" description="新建一条公告，发布后用户端「消息」页与首页公告栏都能看到。" />
                  ) : (
                    <Empty bare title="这个状态下没有公告" />
                  )
                }
              />
              <ConfirmModal
                open={withdrawing !== null}
                title={withdrawing && withdrawing.length > 1 ? `撤回 ${withdrawing.length} 条公告？` : '撤回公告？'}
                body="用户端立即隐藏，已推送出去的通知不会撤回。撤回后不能再编辑或重新发布，只能复制为新公告。"
                confirmLabel="撤回"
                tone="danger"
                onConfirm={() => (withdrawing ? withdrawAll(withdrawing) : undefined)}
                onCancel={() => setWithdrawing(null)}
              />
              {selected === null ? null : current === 'new' ? (
                <AnnounceEditor key={`new:${draft.seed}`} data={data} original={null} prefill={draft.form} onCopy={startNew} onClose={close} />
              ) : current ? (
                <AnnounceEditor key={current.id} data={data} original={current} prefill={null} onCopy={startNew} onClose={close} />
              ) : (
                <Modal
                  open
                  size={640}
                  title="公告"
                  onClose={close}
                  headExtra={
                    <Button variant="text" size="sm" aria-label="关闭" onClick={close}>
                      <IconClose />
                    </Button>
                  }
                >
                  <Empty bare title="公告不存在或已删除" />
                </Modal>
              )}
            </div>
          )
        }}
      </QueryView>
    </>
  )
}

/** 行末「⋯」：点它不进详情（点击与按键都拦在这一格里） */
function AnnounceMenu({ a, run }: { a: Announcement; run: (a: Announcement, key: AnnouncementRowKey) => void }) {
  return (
    <span onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
      <Menu
        label={`${a.title} 的操作`}
        triggerLabel={`${a.title} 的操作`}
        triggerClassName={css.menuTrigger}
        trigger={<span aria-hidden="true">⋯</span>}
        align="end"
        entries={announcementRowEntries(a).flatMap((e) => [
          ...(e.separator ? [{ kind: 'separator' as const, key: `sep-${e.key}` }] : []),
          { kind: 'item' as const, key: e.key, label: e.label, danger: e.danger, disabled: e.reason !== null, hint: e.reason ?? undefined, onSelect: () => run(a, e.key) },
        ])}
      />
    </span>
  )
}
