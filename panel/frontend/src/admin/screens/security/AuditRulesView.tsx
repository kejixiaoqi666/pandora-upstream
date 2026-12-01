// 安全「日志 › 高级 › 规则审计」：每个审计名的命中次数、涉及订阅数与命中最多的账号。只有次数，不记访问内容。
import { useState } from 'react'
import { formatCount } from '../../../core/format'
import { href } from '../../../core/router'
import { Empty, QueryView, Segmented, Table } from '../../../ui'
import { AUDIT_RULE_RANGES, useAuditRules, type AuditRuleRange } from './audit-rules'
import css from './security.module.css'

export function AuditRulesView() {
  const [days, setDays] = useState<AuditRuleRange>('7')
  const q = useAuditRules(days)
  return (
    <section>
      <Segmented size="sm" label="时间范围" options={AUDIT_RULE_RANGES} value={days} onChange={setDays} />
      <QueryView
        query={q}
        rows={4}
        isEmpty={(d) => d.rules.length === 0}
        empty={<Empty bare title="这段时间没有命中" description="在节点的分流规则里给规则填「审计名」，节点会按订阅统计命中这条规则的次数（不记访问内容）。" />}
      >
        {(d) => (
          <Table
            boxed
            label="规则审计"
            rowKey={(r) => r.name}
            rows={d.rules}
            columns={[
              { key: 'name', header: '审计名', width: '200px', render: (r) => r.name },
              { key: 'hits', header: '命中次数', width: '110px', align: 'right', render: (r) => formatCount(r.hits) },
              { key: 'subs', header: '涉及订阅', width: '90px', align: 'right', hideOnMobile: true, render: (r) => formatCount(r.subs) },
              {
                key: 'top',
                header: '命中最多的账号',
                render: (r) =>
                  r.top.length === 0
                    ? '—'
                    : r.top.map((t, i) => (
                        <span key={t.user_id}>
                          {i > 0 && '，'}
                          <a className={css.logLink} href={href(`/users/list/${encodeURIComponent(t.user_id)}`)}>
                            {t.email || '已删除的账号'}
                          </a>
                          （{formatCount(t.hits)}）
                        </span>
                      )),
              },
            ]}
          />
        )}
      </QueryView>
    </section>
  )
}
