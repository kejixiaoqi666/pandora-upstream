import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, Card, Input, QueryView, Tag, TextArea } from '../../../ui'
import { Callout } from '../../kit'
import { useGuardSearch } from './behaviorQueries'
import { looksMarked, traceStartOf, type TraceStart } from './behaviorLogic'
import { traceMarkResponse } from './behaviorSchemas'
import { ProfileDrawer, type ProfileTarget } from './ProfileDrawer'
import { useFailure } from './queries'
import css from './guard.module.css'

const KIND_NAME: Record<string, string> = { ip: '来源 IP', account: '账号', token: '订阅令牌' }

/**
 * 溯源：输入 IP、邮箱或令牌哈希找人；订阅被转贴时，粘贴内容按水印查回账号。
 * 地址可带 ?q=（预填并搜索）、?ip= / ?account=（直接打开画像抽屉），⌘K 的「溯源」组与告警的建议靠它直达
 */
export function TraceTab() {
  const { query } = useHashLocation()
  return (
    <div className={css.stack}>
      <SearchCard key={query.toString()} start={traceStartOf(query)} />
      <MarkCard />
    </div>
  )
}

function SearchCard({ start }: { start: TraceStart }) {
  const [text, setText] = useState(start.q)
  const [q, setQ] = useState(start.q)
  const [target, setTarget] = useState<ProfileTarget | null>(start.target)
  const search = useGuardSearch(q)
  return (
    <Card title="找人或找来源" subtitle="输入 IP 地址、邮箱片段，或订阅令牌的哈希前缀（至少 8 位）">
      <form
        className={css.form}
        onSubmit={(e) => {
          e.preventDefault()
          setQ(text.trim())
        }}
      >
          <Input label="搜索" value={text} onChange={(e) => setText(e.target.value)} placeholder="203.0.113.7 或 name@example.com" />
          <div>
          <Button variant="primary" type="submit" disabled={text.trim().length < 2}>
            搜索
          </Button>
          </div>
      </form>
      {q.length >= 2 && (
        <QueryView query={search} rows={2} isEmpty={(d) => d.hits.length === 0} empty={<p className={css.faint}>没有找到。</p>}>
          {(d) => (
            <ul className={css.hitList}>
              {d.hits.map((h) => (
                <li key={`${h.kind}:${h.key}`}>
                  <Tag tone="outline">{KIND_NAME[h.kind] ?? h.kind}</Tag>{' '}
                  {h.kind === 'token' ? (
                    <span className={css.mono}>{h.label}</span>
                  ) : (
                    <button type="button" className={css.link} onClick={() => setTarget({ kind: h.kind === 'ip' ? 'ip' : 'account', key: h.key })}>
                      {h.label}
                    </button>
                  )}
                </li>
              ))}
            </ul>
          )}
        </QueryView>
      )}
      <ProfileDrawer start={target} onClose={() => setTarget(null)} />
    </Card>
  )
}

function MarkCard() {
  const api = useApi()
  const fail = useFailure()
  const [text, setText] = useState('')
  const [target, setTarget] = useState<ProfileTarget | null>(null)
  const trace = useMutation({
    mutationFn: () => api.post('v1/guard/trace-mark', traceMarkResponse, { body: { text } }),
    onError: (e) => fail(e),
  })
  return (
    <Card
      title="按水印查是谁的订阅"
      subtitle="需要先在「防御设置」打开订阅水印；只有打开之后被拉走的订阅才带标记"
      footer={
        <Button variant="primary" busy={trace.isPending} disabled={text.trim() === ''} onClick={() => trace.mutate()}>
          查询
        </Button>
      }
    >
      <div className={css.form}>
        <Callout>把被贴到网上的订阅内容（整份配置，或含 pdwm- 开头标记的那一行），或节点日志里带专属 SNI、专属 short_id 的几行粘贴到下面。Clash、Surge、sing-box 格式带标记，URI 列表不带；Hysteria2、TUIC 的专属 SNI 与 Reality 的专属 short_id 各格式都有。查询会写进审计日志。</Callout>
        <TextArea label="订阅内容" rows={8} value={text} onChange={(e) => setText(e.target.value)} hint={text && !looksMarked(text) ? '内容里没看到水印标记，仍可提交由服务端判断' : undefined} />
      </div>
      {trace.data &&
        (trace.data.hits.length === 0 ? (
          <p className={css.faint}>没有查到：内容里没有标记，或标记不属于任何一份订阅链接。</p>
        ) : (
          <ul className={css.hitList}>
            {trace.data.hits.map((h) => (
              <li key={h.mark}>
                <button type="button" className={css.link} onClick={() => setTarget({ kind: 'account', key: h.user_id })}>
                  {h.email || h.user_id}
                </button>{' '}
                <span className={`${css.mono} ${css.muted}`}>{h.mark}</span> {h.revoked && <Tag tone="warn">该链接已换掉</Tag>}
              </li>
            ))}
          </ul>
        ))}
      <ProfileDrawer start={target} onClose={() => setTarget(null)} />
    </Card>
  )
}
