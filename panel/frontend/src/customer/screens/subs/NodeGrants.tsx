import { useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { failureText } from '../../../core/error-ref'
import { href } from '../../../core/router'
import { formatDate } from '../../../core/format'
import { Reveal, Tag, useToast } from '../../../ui'
import { Bar, Btn, Icon, Rows, SectionTitle, Sheet } from '../../kit'
import { ChoiceList } from '../common/Flow'
import type { Holdings } from '../common/holdings'
import { grantExpiry, grantStatus, grantTrafficView, useBindNodeGrant, usedUpLastPeriod, useMyNodeGrants, type MyNodeGrant } from '../common/node-shop'
import { useSubscriptionUsage } from '../common/subscriptions'
import css from './NodeGrants.module.css'
import sheetCss from './Sheets.module.css'
import subsCss from './Subs.module.css'

const FORM_ID = 'node-bind-form'

/**
 * 我的套餐里的「我的独立节点」：和上下的操作行同一种白底列表，还能用的一行一个，写到期、状态，
 * 有几份订阅时再写放在哪一份；买的节点再画这一期的流量（剩多少 / 每月多少，进度条画的也是剩余，清零日期就是后端的 reset_at）。
 * 已到期的收成一行「已到期 N 个」，点开只列名字与日期，「再买」只给一个（都去选购页的独立节点）。
 * 没有节点或读失败时整块不画，不挡我的套餐。那份订阅用不了时可以换一份放（不自动换）。
 */
export function NodeGrants({ h }: { h: Holdings }) {
  const grants = useMyNodeGrants()
  const tz = useSubscriptionUsage(h.held[0]?.id).data?.timezone
  const [binding, setBinding] = useState<MyNodeGrant | null>(null)
  const [showEnded, setShowEnded] = useState(false)
  const list = grants.data ?? []
  if (list.length === 0) return null
  const live = list.filter((g) => g.state !== 'ended')
  const ended = list.filter((g) => g.state === 'ended')
  const subOf = (id: string | null) => (id ? h.subs.data?.find((x) => x.id === id) : undefined)
  return (
    <section aria-label="我的独立节点">
      <SectionTitle as="h3" className={subsCss.moreTitle}>
        我的独立节点
      </SectionTitle>
      <Rows>
        {live.length > 0 && (
          <ul className={css.list}>
            {live.map((g) => {
              const st = grantStatus(g, tz)
              const t = grantTrafficView(g, tz)
              const where = subOf(g.subscription_id)
              // 只有一份订阅时「放在哪」不用说；还没放进的照样写
              const place = g.subscription_id === null ? '还没放进订阅' : where && h.naming.multi ? `放在${h.naming.who(where)}` : null
              const facts = [grantExpiry(g, tz), place].filter(Boolean).join(' · ')
              return (
                <li key={g.id} className={css.item} aria-label={g.node_name}>
                  <div className={css.head}>
                    <h4 className={css.name}>{g.node_name}</h4>
                    <GrantActions g={g} onBind={() => setBinding(g)} />
                  </div>
                  {/* 状态标签在第二行行首：固定位置，不跟着长短不一的节点名走（12-06 xiaobai） */}
                  <p className={css.facts}>
                    <Tag tone={st.tone}>{st.label}</Tag>
                    <span>{facts}</span>
                  </p>
                  {t && (
                    <div className={css.traffic}>
                      <p className={css.used}>
                        本期剩 <b>{t.remaining}</b> / {t.limit}
                        <span className={css.reset}>{t.reset}</span>
                      </p>
                      <Bar className={css.bar} value={t.left} low={t.low} label={`${g.node_name}剩余流量`} />
                    </div>
                  )}
                  {st.note && <p className={css.note}>{st.note}</p>}
                </li>
              )
            })}
          </ul>
        )}
        {ended.length > 0 && (
          <div className={css.ended}>
            <div className={css.endedHead}>
              <button type="button" className={css.endedToggle} aria-expanded={showEnded} onClick={() => setShowEnded((v) => !v)}>
                已到期 {ended.length} 个
                <Icon name="chev" size={14} className={css.endedChev} />
              </button>
              <a className={css.rebuy} href={href('/plans', { kind: 'node' })}>
                再买 ›
              </a>
            </div>
            <Reveal open={showEnded}>
              <ul className={css.endedList}>
                {ended.map((g) => (
                  <li key={g.id}>
                    <span>{g.node_name}</span>
                    {g.expires_at && <small>{formatDate(g.expires_at, tz)}</small>}
                  </li>
                ))}
              </ul>
            </Reveal>
          </div>
        )}
      </Rows>
      <BindSheet grant={binding} h={h} onClose={() => setBinding(null)} />
    </section>
  )
}

/** 行尾的动作：能换就给「换一份放」；有到期日的给「续费」，去选购页的独立节点。长期有效且在用的不给按钮 */
function GrantActions({ g, onBind }: { g: MyNodeGrant; onBind: () => void }) {
  const renew = g.expires_at !== null
  if (!g.can_rebind && !renew) return null
  return (
    <div className={css.acts}>
      {g.can_rebind && (
        <Btn size="sm" tone={g.state === 'paused' && !g.traffic ? 'primary' : 'soft'} onClick={onBind}>
          换一份放
        </Btn>
      )}
      {renew && (
        <Btn size="sm" tone={g.state === 'paused' && usedUpLastPeriod(g) ? 'primary' : 'soft'} href={href('/plans', { kind: 'node' })}>
          续费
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
