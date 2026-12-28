// 用户详情「订阅记录」页签：账号每一次拉取订阅的时间、来源、客户端与结果（风控页签只放最近 50 次）。
// 与「节点访问」同口径：来源 IP 默认打码，「显示」走溯源同一套令牌并写审计；每次查询本身也写审计。
import { useState } from 'react'
import { formatBytes, formatDate, formatRelativeTime } from '../../../core/format'
import { Button, Empty, EmptyValue, Pager, QueryView, Segmented, Table, Time } from '../../../ui'
import { useFailure } from '../../actions'
import { HelpTip } from '../../../components/ui/help-tip'
import { IpLink } from '../../kit'
import { RequestNumber } from '../security/RequestNumber'
import { useTraceReveal } from '../security/queries'
import { fetchResultLabel } from '../security/trace'
import { SUB_FETCH_PAGE, useSubFetches, type UserDetail } from './queries'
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
        <span className={css.muted}>按 UTC 日期筛选，每次查询都记审计</span>
        <HelpTip title="订阅记录">
          <p>用户每次在客户端更新订阅都记一条。</p>
          <p>被拦截名单挡掉的请求不在这里，到「安全 › 日志」看。</p>
        </HelpTip>
      </div>
      <QueryView
        query={q}
        rows={6}
        shape="table"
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
                render: (r) => {
                  // 7 天以上的相对时间就是日期，上面一行已经写了
                  const rel = formatRelativeTime(r.at, now)
                  return (
                    <>
                      <div><Time at={r.at} variant="absolute" /></div>
                      {rel !== formatDate(r.at) && <div className={css.muted}>{rel}</div>}
                    </>
                  )
                },
              },
              {
                key: 'ip',
                header: 'IP',
                // 打码加「显示」与完整 IPv4 都放得下，点开时右边几列不跟着挪
                width: '180px',
                mono: true,
                render: (r) => {
                  const shown = revealed[r.reveal]
                  if (shown) return <IpLink ip={shown}>{shown}</IpLink>
                  return (
                    <>
                      {r.ip_masked || <EmptyValue />}
                      {r.reveal && (
                        <Button size="sm" variant="text" disabled={pending[r.reveal]} onClick={() => onReveal(r.reveal)}>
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
                    <div>{r.format || <EmptyValue />}</div>
                    <div className={css.muted} title="这次用的订阅链接的令牌前缀，换过链接的账号能分出新旧链接">
                      {r.token_prefix ? `${r.token_prefix}…` : <EmptyValue />}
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
              ) : undefined
            }
          />
        )}
      </QueryView>
    </section>
  )
}
