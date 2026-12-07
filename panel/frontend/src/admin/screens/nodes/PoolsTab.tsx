import { PlusSignIcon } from '@hugeicons-pro/core-stroke-rounded'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { navigate } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, Checkbox, ConfirmModal, Empty, Input, Menu, Modal, QueryView, Select, Table, Tag, useToast } from '../../../ui'
import { EmptyArt, PageActions } from '../../kit'
import { UK, useUserGroups } from '../users/queries'
import { assignableGroups, groupOptionLabel } from '../users/groups'
import {
  createPoolBody,
  emptyPoolForm,
  patchPoolBody,
  planNamesLabel,
  POOL_STATUS,
  poolDeleteBlock,
  poolFlags,
  poolFormFrom,
  poolGroupsLabel,
  type PoolForm,
} from './pools'
import pl from '../plans/Plans.module.css'
import x from './infra.module.css'
import css from './nodes.module.css'
import { useFailure, useInvalidateNodes, usePools } from './queries'
import { okResponse, poolCreated, POOL_STATUSES, type Pool, type PoolStatus } from './schemas'

/**
 * 权限组列表（12-06 减法：卡片改成与套餐同一种装盒表格）：名称旁只标例外（poolFlags），
 * 节点只写个数、点开再看是哪几个；删除收进「⋯」，不能删时菜单项上直接写原因。不放页面级说明。
 */
export function PoolsTab() {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const pools = usePools()
  const [editing, setEditing] = useState<Pool | 'new' | null>(null)
  const [removing, setRemoving] = useState<Pool | null>(null)
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set())
  const toggle = (id: string) => setOpen((cur) => {
    const next = new Set(cur)
    if (!next.delete(id)) next.add(id)
    return next
  })

  const remove = async (p: Pool) => {
    try {
      await api.delete(`v1/node-pools/${p.id}`, okResponse)
      toast(`权限组「${p.name}」已删除`)
    } catch (e) {
      fail(e)
    } finally {
      setRemoving(null)
      void invalidate()
    }
  }

  return (
    <div className={css.stack}>
      <PageActions>
        <Button variant="primary" icon={PlusSignIcon} onClick={() => setEditing('new')}>
          新建权限组
        </Button>
      </PageActions>

      <QueryView query={pools} rows={4} isEmpty={(d) => d.length === 0} empty={<Empty bare icon={<EmptyArt module="nodes" />} title="还没有权限组" description="新建一个权限组，再在节点里选它、在套餐里绑定它" />}>
        {(list) => (
          <Table
            boxed
            overflowVisible
            fixedLayout
            label="权限组"
            rowKey={(p) => p.id}
            rows={list}
            onRowClick={(p) => setEditing(p)}
            columns={[
              {
                key: 'name',
                header: '名称',
                render: (p) => {
                  const groups = poolGroupsLabel(p)
                  return (
                    <span className={pl.cellName}>
                      {/* 标签固定在这一格右端，各行对齐 */}
                      <span className="tag-end">
                        <span className={pl.nameText} title={p.name}>
                          {p.name}
                        </span>
                        <span>
                          {poolFlags(p).map((f) => (
                            <Tag key={f.label} tone={f.tone} title={f.hint}>
                              {f.label}
                            </Tag>
                          ))}
                          {groups && <Tag tone="neutral">{groups}</Tag>}
                          {/* 手机上「节点」列收起（固定宽的列会把名称挤成 0 宽），个数挪到这里，照样能点开 */}
                          <span className="m-only-inline" onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
                            <button type="button" className={x.moreChip} aria-expanded={open.has(p.id)} disabled={p.members.length === 0} onClick={() => toggle(p.id)}>
                              {p.nodes} 个节点
                            </button>
                          </span>
                        </span>
                      </span>
                      {/* 展开的节点放在名称格里（不用表格的展开行：手机上收起的列会让跨列算错、把表挤窄） */}
                      {open.has(p.id) && <PoolMembers pool={p} />}
                    </span>
                  )
                },
              },
              {
                key: 'nodes',
                header: '节点',
                width: '96px',
                align: 'right',
                hideOnMobile: true,
                // 个数右对齐、等宽数字（12-06）；点数字展开是哪几个
                render: (p) =>
                  p.members.length === 0 ? (
                    <span className={`${css.faint} ${x.num}`}>0</span>
                  ) : (
                    <span onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
                      <button type="button" className={x.countBtn} aria-expanded={open.has(p.id)} aria-label={open.has(p.id) ? `收起 ${p.nodes} 个节点` : `展开 ${p.nodes} 个节点`} onClick={() => toggle(p.id)}>
                        {p.nodes}
                      </button>
                    </span>
                  ),
              },
              {
                key: 'plans',
                header: '绑定套餐',
                hideOnMobile: true,
                // 没绑套餐只在这里写「—」，名称旁不再挂「没绑套餐」标签（12-06：同一件事说一次）；悬停给下一步
                render: (p) => (
                  <span className={pl.ellipsisBlock} title={p.plan_names.length ? planNamesLabel(p) : '套餐用户暂时用不到：在套餐详情「权限组」里选上它'}>
                    {planNamesLabel(p)}
                  </span>
                ),
              },
              {
                key: 'op',
                header: '',
                width: '96px',
                align: 'right',
                render: (p) => {
                  const block = poolDeleteBlock(p)
                  return (
                    <span className={pl.rowActs} onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
                      <button type="button" className={pl.rowLink} onClick={() => setEditing(p)}>
                        编辑
                      </button>
                      <Menu
                        label={`${p.name}的操作`}
                        triggerLabel={`${p.name}的操作`}
                        triggerClassName={pl.menuTrigger}
                        trigger={<span aria-hidden="true">⋯</span>}
                        align="end"
                        entries={[{ kind: 'item', key: 'delete', label: '删除…', hint: block ?? undefined, danger: block === null, disabled: block !== null, onSelect: () => setRemoving(p) }]}
                      />
                    </span>
                  )
                },
              },
            ]}
          />
        )}
      </QueryView>

      {editing !== null && <PoolModal pool={editing === 'new' ? null : editing} onClose={() => setEditing(null)} />}
      {/* 不可撤销：长按确认（xiaobai 12-06 定） */}
      {/* 后台外框把 tone="danger" 的确认键换成长按「按住删除权限组」（ui/Modal 的 HoldDangerConfirms） */}
      <ConfirmModal
        open={removing !== null}
        title={`删除权限组「${removing?.name ?? ''}」？`}
        body="删除后不能恢复。已归档套餐上的绑定一起解除；节点、套餐都不受影响。"
        confirmLabel="删除权限组"
        tone="danger"
        onConfirm={() => (removing ? remove(removing) : undefined)}
        onCancel={() => setRemoving(null)}
      />
    </div>
  )
}

/** 展开的节点：点一个进节点详情（点芯片不触发整行的「编辑」） */
function PoolMembers({ pool: p }: { pool: Pool }) {
  return (
    <div className={x.chips} onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
      {p.members.map((m) => (
        <button key={m.id} type="button" className={`${x.memberChip} ${x.chipButton}`} onClick={() => navigate(`/nodes/nodes/${m.id}`)} aria-label={`打开节点 ${m.name}`}>
          {m.name}
        </button>
      ))}
    </div>
  )
}

function PoolModal({ pool, onClose }: { pool: Pool | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const queryClient = useQueryClient()
  const [form, setForm] = useState<PoolForm>(() => (pool ? poolFormFrom(pool) : emptyPoolForm()))
  const [errors, setErrors] = useState<Record<string, string>>({})

  const save = useMutation({
    mutationFn: async (body: Record<string, unknown>) => {
      if (pool) await api.post(`v1/node-pools/${pool.id}`, okResponse, { body })
      else await api.post('v1/node-pools', poolCreated, { body })
    },
    onSuccess: () => {
      toast(pool ? '权限组已保存' : '权限组已创建')
      void invalidate()
      // 用户组列表的「可用权限组」来自这份名单
      void queryClient.invalidateQueries({ queryKey: [...UK, 'groups'] })
      onClose()
    },
    onError: (error) => fail(error, setErrors),
  })

  const submit = () => {
    if (!form.name.trim()) return setErrors({ name: '名称必填' })
    setErrors({})
    if (!pool) return save.mutate(createPoolBody(form))
    const body = patchPoolBody(pool, form)
    if (!body) return onClose()
    save.mutate(body)
  }

  return (
    <Modal
      open
      onClose={onClose}
      size={440}
      title={pool ? '编辑权限组' : '新建权限组'}
      actions={
        <>
          <Button size="dialog" variant="text" onClick={onClose}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={save.isPending} onClick={submit}>
            保存
          </Button>
        </>
      }
    >
      <div className={css.stack}>
        <div className={css.grid2}>
          <Input label="名称" value={form.name} error={errors.name} disabled={save.isPending} onChange={(e) => setForm({ ...form, name: e.target.value })} placeholder="如 亚太精选" />
          {pool ? (
            <Input label="标识" mono value={form.code} disabled readOnly />
          ) : (
            <Input label="标识（可选）" mono value={form.code} error={errors.code} disabled={save.isPending} onChange={(e) => setForm({ ...form, code: e.target.value })} placeholder="留空由名称生成" hint="建好后不能改" />
          )}
          <Input label="备注（可选）" value={form.region} disabled={save.isPending} onChange={(e) => setForm({ ...form, region: e.target.value })} placeholder="如 APAC" />
          {pool && <Select label="状态" value={form.status} disabled={save.isPending} onChange={(e) => setForm({ ...form, status: e.target.value as PoolStatus })} options={POOL_STATUSES.map((v) => ({ value: v, label: POOL_STATUS[v].label }))} />}
        </div>
        <PoolGroups
          picked={form.groupIds}
          disabled={save.isPending}
          error={errors.allowed_user_group_ids}
          onChange={(ids) => setForm({ ...form, groupIds: ids })}
        />
      </div>
    </Modal>
  )
}

/**
 * R104「仅限用户组」多选：不选 = 所有买了绑定套餐的用户都能用；选了 = 只有这些组的用户能用，默认组（未分组）的用户用不了。
 */
function PoolGroups({ picked, disabled, error, onChange }: { picked: readonly string[]; disabled: boolean; error?: string; onChange: (ids: string[]) => void }) {
  const groups = useUserGroups()
  const toggle = (id: string) => onChange(picked.includes(id) ? picked.filter((g) => g !== id) : [...picked, id])
  // 停用的组隐藏；打开时已勾选的与当前勾选的照样显示并标「（已停用）」（误点取消后还能勾回来）
  const [initial] = useState(() => [...picked])
  const shown = assignableGroups(groups.data ?? [], [...initial, ...picked])
  return (
    <fieldset className={`${css.stack} ${x.fieldset}`}>
      <legend className={css.faint}>仅限用户组（不选 = 不限定；选了后，未分组的用户用不了）</legend>
      {groups.isPending ? (
        <span className={css.faint}>正在读取用户组…</span>
      ) : groups.isError ? (
        <span className={css.faint}>用户组读取失败，稍后再试。</span>
      ) : shown.length === 0 ? (
        <span className={css.faint}>还没有可选的用户组，先到「用户 · 用户组」建一个或启用。</span>
      ) : (
        <div className={x.groupChecks}>
          {shown.map((g) => (
            <Checkbox key={g.id} label={groupOptionLabel(g)} checked={picked.includes(g.id)} disabled={disabled} onChange={() => toggle(g.id)} />
          ))}
        </div>
      )}
      {error && (
        <span className={x.fieldError} role="alert">
          {error}
        </span>
      )}
    </fieldset>
  )
}
