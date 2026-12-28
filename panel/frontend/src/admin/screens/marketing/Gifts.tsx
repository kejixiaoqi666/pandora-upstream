import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { Add01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { formatCount, formatDateTime, formatMoney } from '../../../core/format'
import { navigate } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, Card, ConfirmModal, Empty, FilterTabs, Pager, QueryView, Select, StatStrip, Table, Tag, Time, type TableColumn, useToast } from '../../../ui'
import { EmptyArt, PageActions, Row, RowList } from '../../kit'
import { GenerateModal, OneTimeModal, useBatchExport } from './GenerateCodes'
import { TemplateModal } from './TemplateDrawer'
import local from './Gifts.module.css'
import { TEMPLATE_TYPE_LABEL, batchLabel, grantedLabel, redeemRate, templateFace, templateStatusBody } from './gift-model'
import css from './marketing.module.css'
import {
  useFailure,
  useGiftBatches,
  useGiftStats,
  useGiftTemplates,
  useGiftUsages,
  useInvalidateMarketing,
  usePlanCatalog,
} from './queries'
import { templateSaved, type Batch, type CodesGenerated, type GiftStats, type GiftTemplate, type Plan, type Usage } from './schemas'
import { BatchCodes } from './GiftCodes'

type View = 'templates' | 'batches' | 'usages'

const VIEWS: readonly View[] = ['templates', 'batches', 'usages']

const giftPath = (view: View, batchId?: string) => `/marketing/gifts/${view}${batchId ? `/${encodeURIComponent(batchId)}` : ''}`

/** 第四格是已发行通用卡的面额合计 balance_issued（契约） */
function giftStats(s: GiftStats) {
  return [
    { label: '已发行', value: formatCount(s.codes_total) },
    { label: '已兑换', value: formatCount(s.codes_used) },
    { label: '兑换率', value: redeemRate(s.codes_used, s.codes_total) },
    { label: '面额合计', value: formatMoney(s.balance_issued) },
  ]
}

export function Gifts({ rest }: { rest: string[] }) {
  const view: View = VIEWS.includes(rest[0] as View) ? (rest[0] as View) : 'templates'
  const stats = useGiftStats()
  const [generated, setGenerated] = useState<CodesGenerated | null>(null)
  const [templateModalOpen, setTemplateModalOpen] = useState(false)
  const [generating, setGenerating] = useState<{ template: GiftTemplate; fresh: boolean } | null>(null)
  const [usageTemplateId, setUsageTemplateId] = useState('')
  const catalog = usePlanCatalog()
  const templates = useGiftTemplates()
  const plans = catalog.isSuccess ? catalog.data : undefined

  return (
    <div className={css.stack}>
      <PageActions>
        <Button variant="primary" icon={Add01Icon} onClick={() => setTemplateModalOpen(true)}>
          新建
        </Button>
      </PageActions>

      <StatStrip label="礼品卡统计" items={stats.data ? giftStats(stats.data) : undefined} />
      <div className={local.toolbarRow}>
        <FilterTabs<View>
          label="礼品卡视图"
          value={view}
          onChange={(v) => navigate(giftPath(v))}
          items={[
            { value: 'templates', label: '模板' },
            { value: 'batches', label: '批次与卡码' },
            { value: 'usages', label: '使用记录' },
          ]}
        />
        <div className={css.spacer} />
        {view === 'usages' && (
          <div className={local.rightMeta}>
            <Select
              aria-label="按模板筛选"
              size="sm"
              value={usageTemplateId}
              onChange={(e) => setUsageTemplateId(e.target.value)}
              options={[{ value: '', label: '全部模板' }, ...(templates.data ?? []).map((t) => ({ value: t.id, label: t.name }))]}
            />
            <span className={css.faint}>最近 200 条</span>
          </div>
        )}
      </div>

      {view === 'templates' && <Templates onGen={(template) => setGenerating({ template, fresh: false })} />}
      {view === 'batches' && <Batches selected={rest[1] ?? null} />}
      {view === 'usages' && <Usages templateId={usageTemplateId} />}

      <TemplateModal
        open={templateModalOpen}
        plans={plans}
        onClose={() => setTemplateModalOpen(false)}
        onCreated={(template) => {
          setTemplateModalOpen(false)
          setGenerating({ template, fresh: true })
        }}
      />
      <GenerateModal
        template={generating?.template ?? null}
        fresh={generating?.fresh ?? false}
        onClose={() => setGenerating(null)}
        onGenerated={(result) => {
          setGenerating(null)
          setGenerated(result)
        }}
      />
      <OneTimeModal
        result={generated}
        onClose={() => {
          if (generated) navigate(giftPath('batches', generated.batch_id))
          setGenerated(null)
        }}
      />
    </div>
  )
}

// ---------------------------------------------------------------------------
// 模板视图（逐行列表）
// ---------------------------------------------------------------------------
function Templates({ onGen }: { onGen: (template: GiftTemplate) => void }) {
  const list = useGiftTemplates()
  const catalog = usePlanCatalog()
  const plans = catalog.isSuccess ? catalog.data : undefined

  return (
      <QueryView
        query={list}
        rows={3}
        isEmpty={(data) => data.length === 0}
        empty={<Empty icon={<EmptyArt module="marketing" />} title="还没有礼品卡模板" description="点右上角「新建」建第一张。" />}
      >
        {(templates) => (
          <Card flush>
            <RowList label="礼品卡模板">
              {templates.map((t) => (
                <TemplateRowItem key={t.id} template={t} plans={plans} onGen={() => onGen(t)} />
              ))}
            </RowList>
          </Card>
        )}
      </QueryView>
  )
}

function TemplateRowItem({
  template: t,
  plans,
  onGen,
}: {
  template: GiftTemplate
  plans: readonly Plan[] | undefined
  onGen: () => void
}) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateMarketing()
  const face = templateFace(t, plans)
  const isPaused = t.status === 'paused'

  const toggleStatus = useMutation({
    mutationFn: () => {
      const nextStatus = isPaused ? 'active' : 'paused'
      return api.post('v1/gift-cards', templateSaved, { body: templateStatusBody(t, nextStatus) })
    },
    onSuccess: () => {
      toast(isPaused ? '已恢复兑换' : '已暂停兑换，已发出的卡码暂时不能用')
      void invalidate()
    },
    onError: (error) => fail(error),
  })

  return (
    <Row
      lead={
        <div className={local.face}>
          <b className={local.faceNum}>{face.face}</b>
          <small className={local.faceKind}>{face.kind}</small>
        </div>
      }
      // 卡种是这张卡是什么，不是例外，写在第二行；标签只标例外（暂停、价格下架），固定在标题行右端、各行对齐
      title={
        <span className={`tag-end ${local.titleLine}`}>
          <span>{t.name}</span>
          <span>
            {isPaused && <Tag tone="warn">暂停兑换</Tag>}
            {t.price_archived && <Tag tone="danger">价格已下架</Tag>}
          </span>
        </span>
      }
      meta={`${TEMPLATE_TYPE_LABEL[t.type]} · 兑换后 ${face.after} · 已发 ${formatCount(t.code_total)} 张 · 已兑 ${formatCount(t.code_used)}`}
      actions={
        <>
          <Button size="sm" onClick={onGen}>
            生成卡码
          </Button>
          <Button
            size="sm"
            disabled={toggleStatus.isPending}
            onClick={() => toggleStatus.mutate()}
          >
            {isPaused ? '恢复兑换' : '暂停兑换'}
          </Button>
        </>
      }
    />
  )
}

// ---------------------------------------------------------------------------
// 批次与卡码
// ---------------------------------------------------------------------------
const BATCH_PAGE = 50

function Batches({ selected }: { selected: string | null }) {
  const [offset, setOffset] = useState(0)
  const list = useGiftBatches({ limit: BATCH_PAGE, offset })
  const items = list.isError ? [] : (list.data?.items ?? [])
  const current = items.find((b) => b.id === selected)
  const [exportBatchTarget, setExportBatchTarget] = useState<Batch | null>(null)
  const exporter = useBatchExport(() => setExportBatchTarget(null))

  const total = list.data?.total ?? 0

  const batchColumns: readonly TableColumn<Batch>[] = [
    {
      key: 'batch',
      header: '批次',
      render: (b) => (
        <div>
          <span className={css.mono}>{batchLabel(b)}</span>
          <span className={local.subLine}>
            {formatDateTime(b.created_at)}
            {b.created_by_email ? ` · ${b.created_by_email}` : ''}
          </span>
        </div>
      ),
    },
    {
      key: 'template',
      header: '模板',
      hideOnMobile: true,
      render: (b) => b.template_name,
    },
    {
      key: 'count',
      header: '数量',
      align: 'right',
      render: (b) => <span className="num">{formatCount(b.count)}</span>,
    },
    {
      key: 'export',
      header: '导出',
      hideOnMobile: true,
      render: (b) =>
        b.exported_at ? (
          <span className={css.muted}>已导出 · {b.exported_by_email ?? ''}</span>
        ) : (
          <span>
            <span className={local.warnText}>未导出</span>
          </span>
        ),
    },
    {
      key: 'actions',
      header: '',
      align: 'right',
      // 导出过的不再放灰按钮：「导出」列已经写明
      render: (b) =>
        b.exported_at === null && (
          <Button
            size="sm"
            onClick={(e) => {
              e.stopPropagation()
              setExportBatchTarget(b)
            }}
          >
            一次性导出
          </Button>
        ),
    },
  ]

  const batchFooter =
    total > BATCH_PAGE ? <Pager inline total={total} limit={BATCH_PAGE} offset={offset} onChange={setOffset} /> : undefined

  return (
    <div className={css.stack}>
      {selected ? (
        <>
          <div>
            <Button size="sm" variant="text" onClick={() => navigate(giftPath('batches'))}>
              ← 全部批次
            </Button>
          </div>
          <QueryView query={list} empty={null}>
            {() =>
              current ? (
                <BatchCodes key={current.id} batch={current} onExport={() => setExportBatchTarget(current)} />
              ) : (
                <Empty title="批次不在这一页" description="它可能在别的分页里，或者已经不存在。" />
              )
            }
          </QueryView>
        </>
      ) : (
        <QueryView
          query={list}
          isEmpty={(d) => d.items.length === 0}
          empty={<Empty bare title="还没有批次" description="在「模板」里生成一批卡码后，这里就会出现。" />}
        >
          {(data) => (
            <Table<Batch>
              label="批次"
              boxed
              columns={batchColumns}
              rows={data.items}
              rowKey={(b) => b.id}
              onRowClick={(b) => navigate(giftPath('batches', b.id))}
              footer={batchFooter}
            />
          )}
        </QueryView>
      )}

      <ConfirmModal
        open={exportBatchTarget !== null}
        title={exportBatchTarget ? `一次性导出 ${batchLabel(exportBatchTarget)}？` : ''}
        body="导出的 CSV 含完整卡码，只能导出这一次；之后列表里只显示掩码。请把文件存到安全的位置。"
        confirmLabel="导出 CSV"
        tone="danger"
        onConfirm={() => (exportBatchTarget ? exporter.mutateAsync(exportBatchTarget.id).catch(() => setExportBatchTarget(null)) : undefined)}
        onCancel={() => setExportBatchTarget(null)}
      />
    </div>
  )
}

// ---------------------------------------------------------------------------
// 使用记录视图
// ---------------------------------------------------------------------------
function Usages({ templateId }: { templateId: string }) {
  const list = useGiftUsages(templateId)

  const usageColumns: readonly TableColumn<Usage>[] = [
    {
      key: 'time',
      header: '时间',
      hideOnMobile: true,
      render: (u) => <Time at={u.redeemed_at} variant="absolute" className={css.muted} />,
    },
    {
      key: 'code',
      header: '卡码',
      mono: true,
      render: (u) => u.code_masked,
    },
    {
      key: 'template',
      header: '模板',
      hideOnMobile: true,
      render: (u) => <span className={css.muted}>{u.template_name}</span>,
    },
    {
      key: 'user',
      header: '用户',
      render: (u) => u.user_email,
    },
    {
      key: 'granted',
      header: '获得',
      align: 'right',
      render: (u) => grantedLabel(u),
    },
  ]

  return (
    <QueryView query={list} empty={<Empty bare title="还没有兑换记录" description="用户兑换礼品卡后会出现在这里。" />}>
      {(rows) => (
        <Table<Usage>
          label="使用记录"
          boxed
          columns={usageColumns}
          rows={rows}
          rowKey={(u) => `${u.code_masked}-${u.redeemed_at}`}
        />
      )}
    </QueryView>
  )
}
