import { useMutation, useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, Card, Input, QueryView, Switch, Tag, TextArea, useToast } from '../../../ui'
import {
  MAX_RULE_GROUPS,
  RULE_TYPES,
  checkDrafts,
  draftFrom,
  draftsChanged,
  groupFrom,
  newDraft,
  presetNote,
  ruleGroupsResponseSchema,
  type RuleGroup,
  type RuleGroupDraft,
} from './ruleGroups'
import { SUB_KEY, useFailure, useInvalidateSubscription } from './subscriptionQueries'
import css from './RuleGroups.module.css'

const PATH = 'v1/settings/subscription/rule-groups'

/** 订阅下发页的「分流规则」卡：各组的开关、组名、规则、可用节点，删组、加组，整份保存 */
export function RuleGroups() {
  const api = useApi()
  const query = useQuery({
    queryKey: [...SUB_KEY, 'rule-groups'],
    queryFn: ({ signal }) => api.get(PATH, ruleGroupsResponseSchema, { signal }),
  })
  return (
    <QueryView query={query} rows={4} empty={null}>
      {(data) => <RuleGroupsForm key={JSON.stringify(data.rule_groups)} saved={data.rule_groups} />}
    </QueryView>
  )
}

function RuleGroupsForm({ saved }: { saved: RuleGroup[] }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateSubscription()
  const [drafts, setDrafts] = useState<RuleGroupDraft[]>(() => saved.map(draftFrom))
  const [errors, setErrors] = useState<Record<string, string>>({})

  const save = useMutation({
    mutationFn: (groups: RuleGroup[]) => api.post(PATH, ruleGroupsResponseSchema, { body: { rule_groups: groups } }),
    onSuccess: () => invalidate(),
  })
  const busy = save.isPending
  const dirty = draftsChanged(drafts, saved)

  const update = (key: string, patch: Partial<RuleGroupDraft>) => setDrafts((cur) => cur.map((d) => (d.key === key ? { ...d, ...patch } : d)))
  const remove = (key: string) => setDrafts((cur) => cur.filter((d) => d.key !== key))

  const submit = () => {
    const local = checkDrafts(drafts)
    setErrors(local)
    if (Object.keys(local).length > 0) return
    save.mutate(drafts.map(groupFrom), {
      onSuccess: () => toast('分流规则已保存，客户端下次更新订阅后生效'),
      onError: (e) => fail(e, (fields) => setErrors(fields)),
    })
  }

  const field = (i: number, name: string) => errors[`rule_groups.${i}.${name}`]

  return (
    <Card
      title="分流规则"
      subtitle="命中规则的连接走组里的节点"
      flush
      aria-label="分流规则"
      footer={
        <div className={css.foot}>
          <Button size="sm" disabled={busy || drafts.length >= MAX_RULE_GROUPS} onClick={() => setDrafts((cur) => [...cur, newDraft()])}>
            新加一组
          </Button>
          {errors.rule_groups && <span className={css.error}>{errors.rule_groups}</span>}
          <span className={css.spacer} />
          <Button size="sm" variant="ghost" disabled={!dirty || busy} onClick={() => { setDrafts(saved.map(draftFrom)); setErrors({}) }}>
            还原
          </Button>
          <Button size="sm" variant="primary" disabled={!dirty} busy={busy} onClick={submit}>
            保存
          </Button>
        </div>
      }
    >
      <p className={css.lead}>
        每组在订阅里是一个手选的策略组，规则命中的连接走它。关着的组在任何订阅里都不出现。规则一行一条，写成「类型,值」，类型可用 {RULE_TYPES.join('、')}
        （IP-ASN 只写进 Clash Meta 与 Surge）。组里一个可用节点都没有时，规则改为拒绝。只对 Clash 系、sing-box、Surge、Surfboard 生效。
      </p>
      {drafts.length === 0 && <p className={css.empty}>没有分流组，订阅里不带分流规则。</p>}
      {drafts.map((d, i) => {
        const note = presetNote(d.preset)
        return (
          <section key={d.key} className={css.group} aria-label={`分流组 ${d.name || i + 1}`}>
            <div className={css.head}>
              <Input
                label="组名"
                size="sm"
                value={d.name}
                maxLength={64}
                disabled={busy}
                fieldClassName={css.name}
                error={field(i, 'name') ?? field(i, 'preset')}
                onChange={(e) => update(d.key, { name: e.target.value })}
              />
              <Input
                label="不进这组的落地国家"
                hint="两位国家代码，逗号分隔；留空表示全部节点"
                size="sm"
                mono
                value={d.countries}
                disabled={busy}
                fieldClassName={css.countries}
                error={field(i, 'exclude_countries')}
                onChange={(e) => update(d.key, { countries: e.target.value })}
              />
              <div className={css.headActions}>
                {d.preset !== '' && <Tag tone="neutral">预置</Tag>}
                <Switch
                  label={d.enabled ? '开着' : '关着'}
                  aria-label={`启用 ${d.name || '这一组'}`}
                  checked={d.enabled}
                  disabled={busy}
                  onChange={(e) => update(d.key, { enabled: e.target.checked })}
                />
                <Button size="sm" variant="link" disabled={busy} onClick={() => remove(d.key)}>
                  删除
                </Button>
              </div>
            </div>
            <TextArea
              label="规则（一行一条）"
              mono
              rows={6}
              value={d.rules}
              disabled={busy}
              placeholder={'DOMAIN-SUFFIX,example.com\nIP-CIDR,198.51.100.0/24'}
              error={field(i, 'rules')}
              onChange={(e) => update(d.key, { rules: e.target.value })}
            />
            {note && <p className={css.note}>{note}</p>}
          </section>
        )
      })}
    </Card>
  )
}
