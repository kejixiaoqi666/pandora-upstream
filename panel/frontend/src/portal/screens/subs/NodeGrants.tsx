import { useState } from 'react'
import { isApiError } from '../../../core/api'
import { href } from '../../../core/router'
import { Tag, useToast } from '../../../ui'
import { Btn, Row, Rows, SectionTitle, Sheet } from '../../kit'
import { ChoiceList } from '../common/Flow'
import type { Holdings } from '../common/holdings'
import { myGrantExpiry, myGrantStatus, myGrantTraffic, useBindNodeGrant, useMyNodeGrants, type MyNodeGrant } from '../common/nodeShop'
import css from './Sheets.module.css'
import subsCss from './Subs.module.css'
import { failureText } from '../../../core/error-ref'

const FORM_ID = 'node-bind-form'

/**
 * 我的套餐里的「我的独立节点」：每个节点一行，写放在哪一份、到期、状态（在用 / 暂停 / 已到期）。
 * 节点只在它放的那一份的链接里出现；买的节点按自己的每月额度计流量，后台加的不限额节点流量记在那一份上；那一份不能用了节点暂停，等用户「换一份放」（不自动换，用户 11-11 定）。
 * 续费去选购页的「独立节点」（续费沿用原来那一份）。没有节点时整块不画；读失败也不画，不挡我的套餐。
 */
export function NodeGrants({ h }: { h: Holdings }) {
  const grants = useMyNodeGrants()
  const [binding, setBinding] = useState<MyNodeGrant | null>(null)
  const list = grants.data ?? []
  if (list.length === 0) return null
  const nameOf = (id: string | null) => {
    const s = id ? h.subs.data?.find((x) => x.id === id) : undefined
    return s ? h.naming.sn(s) : null
  }
  return (
    <>
      <SectionTitle as="h3" className={subsCss.moreTitle}>
        我的独立节点
      </SectionTitle>
      <Rows aria-label="我的独立节点">
        {list.map((g) => {
          const st = myGrantStatus(g)
          const where = nameOf(g.subscription_id)
          const sub = [where ? `放在「${where}」` : g.subscription_id === null ? '还没放进套餐' : null, myGrantExpiry(g), myGrantTraffic(g), st.note].filter(Boolean).join(' · ')
          return (
            <Row
              key={g.id}
              icon="chart"
              title={
                <>
                  {g.node_name} <Tag tone={st.tone}>{st.label}</Tag>
                </>
              }
              sub={sub}
              end={<GrantActions g={g} h={h} onBind={() => setBinding(g)} />}
            />
          )
        })}
      </Rows>
      <BindSheet grant={binding} h={h} onClose={() => setBinding(null)} />
    </>
  )
}

/**
 * 一行右侧的动作：能换就给「换一份放」；暂停又换不了时去看放它的那一份（续费、重置在那张卡上），那一份已经不在手上就去选购；
 * 节点有到期日时给「续费」（已到期写「再买」），去选购页的独立节点。长期有效且在用的不给按钮。
 */
function GrantActions({ g, h, onBind }: { g: MyNodeGrant; h: Holdings; onBind: () => void }) {
  const acts = []
  if (g.can_rebind) {
    acts.push(
      <Btn key="bind" size="sm" tone={g.state === 'paused' ? 'primary' : 'soft'} onClick={onBind}>
        换一份放
      </Btn>,
    )
  } else if (g.state === 'paused' && g.subscription_id !== null) {
    const held = h.held.some((s) => s.id === g.subscription_id)
    acts.push(
      <Btn key="sub" size="sm" href={held ? href('/subs', { c: g.subscription_id }) : href('/plans')}>
        {held ? '看那一份' : '去选购'}
      </Btn>,
    )
  }
  if (g.state === 'ended' || g.expires_at !== null) {
    acts.push(
      <Btn key="renew" size="sm" tone="soft" href={href('/plans', { kind: 'node' })}>
        {g.state === 'ended' ? '再买' : '续费'}
      </Btn>,
    )
  }
  return acts.length ? <span className={css.rowActs}>{acts}</span> : null
}

/** 弹层「换一份放」：只列能放的那几份（同一个套餐、正在用的），选了就换；Sheet 一直挂着，表单按授权重建 */
function BindSheet({ grant, h, onClose }: { grant: MyNodeGrant | null; h: Holdings; onClose: () => void }) {
  const bind = useBindNodeGrant()
  return (
    <Sheet
      open={grant !== null}
      onClose={onClose}
      title="换一份放"
      dismissible={!bind.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={onClose}>
            取消
          </Btn>
          <Btn type="submit" form={FORM_ID} busy={bind.isPending}>
            换过去
          </Btn>
        </>
      }
    >
      {grant && <BindForm key={grant.id} grant={grant} h={h} bind={bind} onClose={onClose} />}
    </Sheet>
  )
}

function BindForm({ grant, h, bind, onClose }: { grant: MyNodeGrant; h: Holdings; bind: ReturnType<typeof useBindNodeGrant>; onClose: () => void }) {
  const toast = useToast()
  const subs = h.subs.data ?? []
  const options = grant.bind_targets.flatMap((id) => {
    const s = subs.find((x) => x.id === id)
    return s ? [{ key: id, label: h.naming.sn(s), sub: s }] : []
  })
  const [picked, setPicked] = useState<string | null>(options.length === 1 ? options[0]!.key : null)
  const [error, setError] = useState<string | null>(null)
  const from = grant.subscription_id ? subs.find((x) => x.id === grant.subscription_id) : undefined

  function save() {
    if (bind.isPending) return
    if (!picked) {
      setError('先选一份')
      return
    }
    setError(null)
    bind.mutate(
      { id: grant.id, subscriptionId: picked },
      {
        onSuccess: () => {
          const to = options.find((o) => o.key === picked)
          toast(`「${grant.node_name}」已换到「${to?.label ?? '这一份'}」，在 App 里更新一次就能看到`)
          onClose()
        },
        onError: (e) => {
          if (isApiError(e, 'validation_failed') && e.fields?.subscription_id) setError(e.fields.subscription_id)
          else setError(failureText(e, '没换成，请稍后再试'))
        },
      },
    )
  }

  return (
    <form
      id={FORM_ID}
      className={css.body}
      onSubmit={(e) => {
        e.preventDefault()
        save()
      }}
    >
      <p className={css.faint}>
        「{grant.node_name}」{from ? `现在放在「${h.naming.sn(from)}」` : '现在没放进任何一份'}。换过去以后，它只出现在那一份的链接里，{grant.traffic ? '流量照旧按这个节点自己的每月额度算。' : '用的流量也记在那一份上。'}
      </p>
      {options.length === 0 ? (
        <p className={css.faint}>现在没有能放它的那一份：要是同一个套餐、正在用的。</p>
      ) : (
        <ChoiceList
          label="放进哪一份"
          selected={picked}
          onSelect={(k) => {
            setPicked(k)
            setError(null)
          }}
          items={options.map((o) => ({ key: o.key, label: o.label, desc: o.sub.plan_name }))}
        />
      )}
      {error && (
        <p className={css.error} role="alert">
          {error}
        </p>
      )}
      <p className={css.faint}>原来那一份的 App 里，这个节点在下次更新后消失。</p>
    </form>
  )
}
