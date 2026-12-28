import { useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { href } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, Card, Input, QueryView, Time } from '../../../ui'
import { HISTORY_KINDS } from './gateway-history'
import { lookupNumber, recordedAction, requestLookupResponse, type RequestLookupResult } from './request-lookup'
import { clientFamilyLabel, fetchResultLabel } from './trace'
import css from './RequestLookup.module.css'

const invalid = '请输入带连字符的完整请求编号，不能只填末八位。'

function Account({ id, email, missing }: { id: string | null; email: string; missing: string }) {
  return id ? <a href={href('/users/list/' + id)} title={id}>{email || id}</a> : <>{missing}</>
}

function Count({ rows, more }: { rows: number; more: boolean }) {
  return <small>{more ? `仅显示最新 ${rows} 条，另有更早记录` : `${rows} 条`}</small>
}

function Results({ data }: { data: RequestLookupResult }) {
  const { gateway, fetches } = data
  return <div className={css.results}>
    <p className={css.ref}>查询编号 <code>{data.request_id}</code></p>
    <div className={css.sources}>
      <section aria-label="网关归档结果">
        <h3>网关归档 <Count rows={gateway.rows.length} more={gateway.has_more} /></h3>
        {gateway.rows.length === 0 && <p>没有带此全号的网关归档。</p>}
        {gateway.rows.map((r) => <article key={r.source_id}>
          <strong>{recordedAction(r.action)}</strong>
          <div><Time at={r.at} variant="absolute" /> · {HISTORY_KINDS.find(([kind]) => kind === r.kind)?.[1] ?? r.kind}</div>
          <dl><dt>归档关联账号</dt><dd><Account id={r.user_id} email={r.email} missing="未关联账号" /></dd>
            <dt>归档来源编号</dt><dd><code>{r.source_id}</code></dd></dl>
        </article>)}
      </section>
      <section aria-label="订阅拉取结果">
        <h3>订阅拉取 <Count rows={fetches.rows.length} more={fetches.has_more} /></h3>
        {fetches.rows.length === 0 && <p>没有带此全号的拉取记录。</p>}
        {fetches.rows.map((r) => <article key={r.id}>
          <strong>{r.result === 'ok' ? '服务端已生成订阅' : fetchResultLabel(r.result)}{r.ops && ' · 运维拉取'}</strong>
          <div><Time at={r.at} variant="absolute" /> · {clientFamilyLabel(r.ua_family)}{r.format && ` · ${r.format}`}</div>
          <dl><dt>订阅属主</dt><dd><Account id={r.user_id} email={r.email} missing="未识别属主" /></dd>
            <dt>订阅份编号</dt><dd><code>{r.subscription_id ?? '未记录'}</code></dd>
            <dt>凭据编号</dt><dd><code>{r.credential_id ?? '未记录'}</code></dd>
            <dt>拉取记录编号</dt><dd><code>{r.id}</code></dd></dl>
        </article>)}
      </section>
    </div>
  </div>
}

/** 只把已提交的合法全号写回地址；编辑下一次查询时不在新输入下面保留旧编号的结果。 */
export function RequestLookup({ raw, onSearch }: { raw: string; onSearch: (id: string) => void }) {
  const id = lookupNumber(raw)
  const [previous, setPrevious] = useState(raw)
  const [draft, setDraft] = useState(id ?? '')
  const [error, setError] = useState(Boolean(raw && !id))
  const input = useRef<HTMLInputElement>(null)
  if (raw !== previous) {
    setPrevious(raw); setDraft(id ?? ''); setError(Boolean(raw && !id))
  }
  const api = useApi()
  const result = useQuery({
    queryKey: ['admin', 'guard', 'request-lookup', id], enabled: id !== null,
    queryFn: ({ signal }) => api.get('v1/guard/request-lookup', requestLookupResponse, { query: { request_id: id }, signal }),
  })
  return <Card title="按请求编号查订阅">
    <form className={css.form} onSubmit={(e) => {
      e.preventDefault()
      const full = lookupNumber(draft)
      if (!full) { setError(true); input.current?.focus(); return }
      setError(false); setDraft(full)
      if (full === id) void result.refetch()
      else onSearch(full)
    }}>
      <Input ref={input} label="完整请求编号" mono value={draft} autoComplete="off" spellCheck={false} placeholder="粘贴带连字符的 UUID" aria-invalid={error || undefined} aria-describedby={error ? 'request-lookup-error' : undefined}
        onChange={(e) => { setDraft(e.target.value); setError(false) }} />
      <div className={css.buttons}><Button type="submit" variant="primary">查询</Button>
        <Button disabled={!raw && !draft && !error} onClick={() => { setDraft(''); setError(false); if (raw) onSearch(''); input.current?.focus() }}>清空</Button></div>
      {error && <p id="request-lookup-error" role="alert" className={css.error}>{invalid}</p>}
    </form>
    {id && lookupNumber(draft) === id && <QueryView query={result} rows={2} empty={null}>{(data) => <Results data={data} />}</QueryView>}
  </Card>
}
