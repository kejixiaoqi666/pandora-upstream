// 用户详情「节点访问」页签：账号在节点上访问了哪些目标（按 UTC 日汇总），以及命中带审计名的分流规则的次数。来源 IP 默认打码，「显示」走溯源同一套令牌并写审计。
import { useEffect, useState } from 'react'
import { formatCount, formatDateTime } from '../../../core/format'
import { Button, Empty, Pager, QueryView, SearchField, Segmented, Table } from '../../../ui'
import { useFailure } from '../../actions'
import { Callout, SectionTitle } from '../../kit'
import { useTraceReveal } from '../security/queries'
import { NODE_ACCESS_PAGE, useNodeAccess, useUserAuditHits, type UserDetail } from './api'
import css from './Detail.module.css'
import { ACCESS_RANGES, accessRange, activeText, accessSourceText, accessTarget, gapLines, type AccessRange } from './nodeAccess'

export function NodeAccessTab({ d, now }: { d: UserDetail; now: Date }) {
  const [days, setDays] = useState<AccessRange>('7')
  const [dst, setDst] = useState('')
  const [dstText, setDstText] = useState('')
  const [offset, setOffset] = useState(0)
  const range = accessRange(days, now)
  const q = useNodeAccess(d.id, { ...range, dst, offset })
  const audit = useUserAuditHits(d.id, Number(days))

  useEffect(() => {
    if (dstText === dst) return
    const timer = setTimeout(() => {
      setDst(dstText.trim())
      setOffset(0)
    }, 400)
    return () => clearTimeout(timer)
  }, [dstText, dst])

  const reveal = useTraceReveal()
  const fail = useFailure()
  const [revealed, setRevealed] = useState<Record<string, string>>({})
  const [pending, setPending] = useState<Record<string, boolean>>({})
  const onReveal = (token: string) => {
    if (!token || pending[token]) return
    setPending((m) => ({ ...m, [token]: true }))
    void reveal(token)
      .then((x) => setRevealed((m) => ({ ...m, [token]: x.ip })))
      .catch((e) => fail(e))
      .finally(() => setPending((m) => ({ ...m, [token]: false })))
  }

  return (
    <section>
      <SectionTitle hint="按 UTC 日汇总 · 每次查询都会写入审计（只记账号和范围，不记目标）">节点访问</SectionTitle>
      <div className={css.accessBar}>
        <Segmented
          size="sm"
          label="时间范围"
          options={ACCESS_RANGES}
          value={days}
          onChange={(v) => {
            setDays(v)
            setOffset(0)
          }}
        />
        <SearchField aria-label="按目标搜索" placeholder="目标域名或地址（包含匹配）" value={dstText} onChange={(e) => setDstText(e.target.value)} />
      </div>
      <QueryView
        query={q}
        rows={4}
        isEmpty={(p) => p.total === 0 && p.gaps.length === 0}
        empty={<Empty bare title="这段时间没有记录" description="节点访问留证默认关闭；打开后，用户经节点访问的目标会按天汇总在这里。" />}
      >
        {(page) => {
          const lines = gapLines(page.gaps)
          return (
            <>
              {lines.length > 0 && (
                <Callout>
                  这段时间的记录不完整，下面的数字可能偏少：
                  <ul className={css.gapList}>
                    {lines.map((l) => (
                      <li key={l}>{l}</li>
                    ))}
                  </ul>
                </Callout>
              )}
              <Table
                boxed
                label="节点访问"
                rowKey={(r) => `${r.server_id}|${r.day}|${r.reveal}|${r.inbound}|${r.dst}|${r.port}|${r.network}`}
                rows={page.items}
                empty={<Empty bare title="没有匹配的记录" description="换个时间范围或去掉目标筛选试试。" />}
                columns={[
                  { key: 'day', header: '日期', width: '100px', render: (r) => <span className={css.muted}>{r.day}</span> },
                  { key: 'dst', header: '目标', mono: true, render: (r) => accessTarget(r) },
                  {
                    key: 'src',
                    header: '来源',
                    mono: true,
                    hideOnMobile: true,
                    render: (r) => {
                      const shown = revealed[r.reveal]
                      return (
                        <>
                          {shown ?? accessSourceText(r)}
                          {r.reveal && !shown && (
                            <Button size="sm" variant="link" disabled={pending[r.reveal]} onClick={() => onReveal(r.reveal)}>
                              显示
                            </Button>
                          )}
                        </>
                      )
                    },
                  },
                  { key: 'conns', header: '连接', width: '80px', align: 'right', render: (r) => formatCount(r.conns) },
                  {
                    key: 'fail',
                    header: '失败',
                    width: '70px',
                    align: 'right',
                    hideOnMobile: true,
                    render: (r) => (r.fail > 0 ? <span className={css.warn}>{formatCount(r.fail)}</span> : '0'),
                  },
                  {
                    key: 'active',
                    header: '活跃时段',
                    width: '190px',
                    hideOnMobile: true,
                    render: (r) => {
                      const t = activeText(r.day, r.active)
                      return <span className={css.muted}>{t || `${formatDateTime(r.first_at)} – ${formatDateTime(r.last_at)}`}</span>
                    },
                  },
                ]}
                footer={
                  page.total > NODE_ACCESS_PAGE ? (
                    <Pager inline total={page.total} limit={NODE_ACCESS_PAGE} offset={offset} onChange={setOffset} />
                  ) : (
                    <span>共 {page.total} 条</span>
                  )
                }
              />
            </>
          )
        }}
      </QueryView>
      <SectionTitle hint="分流规则填了审计名才统计 · 只有次数，不记访问内容">规则审计</SectionTitle>
      <QueryView query={audit} rows={2} isEmpty={(p) => p.items.length === 0} empty={<Empty bare title="这段时间没有命中" description="这个账号没有命中带审计名的分流规则。" />}>
        {(p) => (
          <Table
            boxed
            label="规则审计"
            rowKey={(r) => `${r.day}|${r.name}`}
            rows={p.items}
            columns={[
              { key: 'day', header: '日期', width: '100px', render: (r) => <span className={css.muted}>{r.day}</span> },
              { key: 'name', header: '审计名', render: (r) => r.name },
              { key: 'hits', header: '命中次数', width: '110px', align: 'right', render: (r) => formatCount(r.hits) },
            ]}
          />
        )}
      </QueryView>
    </section>
  )
}
