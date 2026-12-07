import { useQuery } from '@tanstack/react-query'
import { useApi } from '../../../shell/runtime'
import { Button, Drawer, QueryView } from '../../../ui'
import { CopyButton } from '../../kit'
import css from './Ops.module.css'
import { diagnosticsSchema } from './queries'

const SECTIONS = { serve: 'serve 进程', worker: 'worker 与任务', node: '节点' } as const

export function DiagnosticsDrawer({ open, onClose }: { open: boolean; onClose: () => void }) {
  const api = useApi()
  const q = useQuery({
    queryKey: ['admin', 'dash', 'diagnostics'], enabled: open,
    queryFn: ({ signal }) => api.get('v1/system/diagnostics', diagnosticsSchema, { signal }),
    staleTime: 0,
  })
  const text = q.data ? [`诊断采样：${q.data.observed_at}`, ...q.data.fields.map((f) => `${SECTIONS[f.section]} / ${f.label}：${f.value}${f.unit ? ` ${f.unit}` : ''} [${f.state}]（来源：${f.source}）`)].join('\n') : ''
  return (
    <Drawer open={open} onClose={onClose} width={720} title="诊断摘要" subtitle="只读聚合值；未知不代表正常，组件读数最多缓存 30 秒">
      <div className={css.drawerStack}>
        <div><Button onClick={() => void q.refetch()} busy={q.isFetching}>重新采样</Button> {q.data && <CopyButton value={text} label="复制诊断摘要" />}</div>
        <QueryView query={q} empty="暂无诊断数据">{(data) => <>
          <p className={css.mono}>采样：{data.observed_at}</p>
          {(Object.keys(SECTIONS) as Array<keyof typeof SECTIONS>).map((section) => <section key={section}>
            <h3 className={css.drawerTitle}>{SECTIONS[section]}</h3>
            <dl className={`${css.facts} ${css.diagnosticFacts}`}>{data.fields.filter((f) => f.section === section).map((f) => <div key={f.key} className={css.diagnosticFact}>
              <dt>{f.label}</dt><dd>{f.value}{f.unit ? ` ${f.unit}` : ''}<br /><small className={css.diagnosticSource}>来源：{f.source} · {f.state === 'unknown' ? '未知' : f.state === 'down' ? '不可用' : f.state === 'warn' ? '需关注' : '已读取'}</small></dd>
            </div>)}</dl>
          </section>)}
        </>}</QueryView>
      </div>
    </Drawer>
  )
}
