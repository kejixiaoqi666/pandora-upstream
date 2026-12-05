// 用户详情「订阅记录」页签：账号每一次拉取订阅的时间、来源、客户端与结果（风控页签只放最近 50 次）。
// 与「节点访问」同口径：来源 IP 默认打码，「显示」走溯源同一套令牌并写审计；每次查询本身也写审计。
import { useState } from 'react'
import { formatBytes, formatDateTime, relativeTime } from '../../../core/format'
import { Button, Empty, Pager, QueryView, Segmented, Table } from '../../../ui'
import { useFailure } from '../../actions'
import { IpLink, SectionTitle } from '../../kit'
import { RequestNumber } from '../security/RequestNumber'
import { useTraceReveal } from '../security/queries'
import { fetchResultLabel } from '../security/trace'
import { SUB_FETCH_PAGE, useSubFetches, type UserDetail } from './api'
import css from './Detail.module.css'
import { FETCH_RANGES, fetchRange, type FetchRange } from './fetches'
import { FetchClient } from './RiskTab'

export function SubFetchTab({ d, now }: { d: UserDetail; now: Date }) {
  const [days, setDays] = useState<FetchRange>('30')
  const [offset, setOffset] = useState(0)
  const q = useSubFetches(d.id, { ...fetchRange(days, now), offset })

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
      <SectionTitle hint="每次在客户端更新订阅都记一条 · 按 UTC 日期筛选 · 每次查询都会写入审计 · 被拦截名单挡掉的请求不在这里，看「安全 › 日志」">
        订阅记录
      </SectionTitle>
      <div className={css.accessBar}>
        <Segmented
          size="sm"
          label="时间范围"
          options={FETCH_RANGES}
          value={days}
          onChange={(v) => {
            setDays(v)
            setOffset(0)
          }}
        />
      </div>
      <QueryView
        query={q}
        rows={6}
        isEmpty={(p) => p.total === 0}
        empty={<Empty bare title="这段时间没有拉取" description="用户在客户端更新订阅后，每一次都会记在这里。换个更长的时间范围试试。" />}
      >
        {(page) => (
          <Table
            boxed
            label="订阅记录"
            rowKey={(r) => `${r.at}|${r.request_id ?? ''}|${r.reveal}|${r.token_prefix}`}
            rows={page.items}
            columns={[
              {
                key: 'at',
                header: '时间',
                width: '150px',
                render: (r) => (
                  <>
                    <div>{formatDateTime(r.at)}</div>
                    <div className={css.muted}>{relativeTime(r.at, now)}</div>
                  </>
                ),
              },
              {
                key: 'ip',
                header: 'IP',
                mono: true,
                render: (r) => {
                  const shown = revealed[r.reveal]
                  if (shown) return <IpLink ip={shown}>{shown}</IpLink>
                  return (
                    <>
                      {r.ip_masked || '—'}
                      {r.reveal && (
                        <Button size="sm" variant="link" disabled={pending[r.reveal]} onClick={() => onReveal(r.reveal)}>
                          显示
                        </Button>
                      )}
                    </>
                  )
                },
              },
              { key: 'family', header: '客户端', hideOnMobile: true, render: (r) => <FetchClient family={r.family} ua={r.ua} /> },
              {
                key: 'result',
                header: '结果',
                // 定宽：1280 宽下右侧详情栏占掉一截，不定宽时这一列会被挤成一字一行
                width: '128px',
                render: (r) => {
                  const detail = [r.node_count != null ? `${r.node_count} 条线路` : '', r.bytes != null ? formatBytes(r.bytes) : ''].filter(Boolean).join(' · ')
                  return (
                    <>
                      <div className={r.result === 'ok' ? undefined : css.warn}>{fetchResultLabel(r.result)}</div>
                      {detail && <div className={css.muted}>{detail}</div>}
                    </>
                  )
                },
              },
              {
                key: 'format',
                header: '格式 / 链接',
                hideOnMobile: true,
                render: (r) => (
                  <>
                    <div>{r.format || '—'}</div>
                    <div className={css.muted} title="这次用的订阅链接的令牌前缀，换过链接的账号能分出新旧链接">
                      {r.token_prefix ? `${r.token_prefix}…` : '—'}
                      {r.ops ? ' · 运维拉取' : ''}
                    </div>
                  </>
                ),
              },
              { key: 'request', header: '请求关联', width: '132px', hideOnMobile: true, hideBelow: 'tight', render: (r) => <RequestNumber id={r.request_id} /> },
            ]}
            footer={
              page.total > SUB_FETCH_PAGE ? (
                <Pager inline total={page.total} limit={SUB_FETCH_PAGE} offset={offset} onChange={setOffset} />
              ) : (
                <span>共 {page.total} 次</span>
              )
            }
          />
        )}
      </QueryView>
    </section>
  )
}
