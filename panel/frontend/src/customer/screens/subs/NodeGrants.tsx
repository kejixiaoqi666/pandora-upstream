import { useState } from 'react'
import { isApiError } from '../../../core/api'
import { failureText } from '../../../core/error-ref'
import { href } from '../../../core/router'
import { Tag, useToast } from '../../../ui'
import { Bar, Btn, SectionTitle, Sheet } from '../../kit'
import { ChoiceList } from '../common/Flow'
import type { Holdings } from '../common/holdings'
import { grantExpiry, grantStatus, grantTrafficView, useBindNodeGrant, useMyNodeGrants, type MyNodeGrant } from '../common/node-shop'
import { useSubscriptionUsage } from '../common/subscriptions'
import css from './NodeGrants.module.css'
import sheetCss from './Sheets.module.css'
import subsCss from './Subs.module.css'

const FORM_ID = 'node-bind-form'

/**
 * 我的套餐里的「我的独立节点」：每个节点一张小卡，写放在哪份订阅、到期、状态；买的节点再画这一期的流量
 * （用了多少 / 每月多少、进度条画剩余、清零日期就是后端的 reset_at）。没有节点或读失败时整块不画，不挡我的套餐。
 * 续费去选购页的「独立节点」（续费沿用原来那份订阅）；那份订阅用不了时可以换一份放（不自动换）。
 */
export function NodeGrants({ h }: { h: Holdings }) {
  const grants = useMyNodeGrants()
  const tz = useSubscriptionUsage(h.held[0]?.id).data?.timezone
  const [binding, setBinding] = useState<MyNodeGrant | null>(null)
  const list = grants.data ?? []
  if (list.length === 0) return null
  const subOf = (id: string | null) => (id ? h.subs.data?.find((x) => x.id === id) : undefined)
  return (
    <>
      <SectionTitle as="h3" className={subsCss.moreTitle}>
        我的独立节点
      </SectionTitle>
      <div className={css.list}>
        {list.map((g) => {
          const st = grantStatus(g, tz)
          const t = grantTrafficView(g, tz)
          const where = subOf(g.subscription_id)
          const facts = [grantExpiry(g, tz), where ? `放在${h.naming.who(where)}` : g.subscription_id === null ? '还没放进订阅' : null].filter(Boolean).join(' · ')
          return (
            <article key={g.id} className={css.card} aria-label={g.node_name}>
              <div className={css.head}>
                <h4 className={css.name}>{g.node_name}</h4>
                <Tag tone={st.tone}>{st.label}</Tag>
              </div>
              <p className={css.facts}>{facts}</p>
              {t ? (
                <div className={css.traffic}>
                  <p className={css.used}>
                    本期用了 <b>{t.used}</b> / {t.limit}
                    <span className={css.reset}>{t.reset}</span>
                  </p>
                  <Bar className={css.bar} value={t.left} low={t.low} label={`${g.node_name}剩余流量`} />
                </div>
              ) : g.state !== 'ended' ? (
                <p className={css.facts}>流量记在放它的那份订阅上</p>
              ) : null}
              {st.note && <p className={css.note}>{st.note}</p>}
              <GrantActions g={g} onBind={() => setBinding(g)} />
            </article>
          )
        })}
      </div>
      <BindSheet grant={binding} h={h} onClose={() => setBinding(null)} />
    </>
  )
}

/** 卡底的动作：能换就给「换一份放」；有到期日的给「续费」（已到期写「再买」），去选购页的独立节点。长期有效且在用的不给按钮 */
function GrantActions({ g, onBind }: { g: MyNodeGrant; onBind: () => void }) {
  const renew = g.state === 'ended' || g.expires_at !== null
  if (!g.can_rebind && !renew) return null
  return (
    <div className={css.acts}>
      {g.can_rebind && (
        <Btn size="sm" tone={g.state === 'paused' && !g.traffic ? 'primary' : 'soft'} onClick={onBind}>
          换一份放
        </Btn>
      )}
      {renew && (
        <Btn size="sm" tone="soft" href={href('/plans', { kind: 'node' })}>
          {g.state === 'ended' ? '再买' : '续费'}
        </Btn>
      )}
    </div>
  )
}

/** 弹层「换一份放」：只列能放的那几份；Sheet 一直挂着，表单按授权重建 */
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
  const options = grant.bind_targets.flatMap((id) => subs.filter((s) => s.id === id))
  const [picked, setPicked] = useState<string | null>(options.length === 1 ? options[0]!.id : null)
  const [error, setError] = useState<string | null>(null)
  const from = grant.subscription_id ? subs.find((x) => x.id === grant.subscription_id) : undefined

  function save() {
    if (bind.isPending) return
    if (!picked) {
      setError('先选一份订阅')
      return
    }
    setError(null)
    bind.mutate(
      { id: grant.id, subscriptionId: picked },
      {
        onSuccess: () => {
          const to = options.find((s) => s.id === picked)
          toast(`「${grant.node_name}」已换到${to ? h.naming.who(to) : '这份订阅'}，在 App 里更新一次就能看到`)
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
      className={sheetCss.body}
      onSubmit={(e) => {
        e.preventDefault()
        save()
      }}
    >
      <p>
        「{grant.node_name}」{from ? `现在放在${h.naming.who(from)}` : '现在没放进任何一份订阅'}。换过去以后，它只出现在那份订阅的链接里；
        {grant.traffic ? '流量照旧按这个节点自己的每月流量算。' : '用的流量也记在那份订阅上。'}
      </p>
      {options.length === 0 ? (
        <p className={sheetCss.faint}>现在没有能放它的订阅：要是正在用的那几份。</p>
      ) : (
        <ChoiceList
          label="放进哪一份订阅"
          selected={picked}
          onSelect={(k) => {
            setPicked(k)
            setError(null)
          }}
          items={options.map((s) => ({ key: s.id, label: h.naming.dn(s), desc: s.plan_name }))}
        />
      )}
      {error && (
        <p className={css.error} role="alert">
          {error}
        </p>
      )}
      <p className={sheetCss.faint}>原来那份订阅的 App 里，这个节点在下次更新后消失。</p>
    </form>
  )
}
