import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { useApi } from '../../../shell/runtime'
import { Button, Card, useToast } from '../../../ui'
import { NO_POOL_HINT } from './basic-form'
import { sameIds } from './routing'
import { PoolPicker } from './PoolPicker'
import { useFailure, useInvalidateNodes, usePools } from './queries'
import { adminNodeSchema, type NodeRow } from './schemas'
import { StandaloneSale } from './StandaloneSale'
import { NodeECH } from './NodeECH'
import css from './xb.module.css'
import { NodeRelaysSection } from './NodeRelays'

export function NodeAccess({ node }: { node: NodeRow }) {
  return (
    <div className={css.stack}>
      <StandaloneSale node={node} />
      <NodePoolSection node={node} />
      <NodeRelaysSection node={node} />
      <NodeECH node={node} />
    </div>
  )
}

/** 权限组：从编辑表单挪出来的独立保存段，一次 PATCH 只带改过的 pool_ids（节点可同时属于多个权限组） */
function NodePoolSection({ node }: { node: NodeRow }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const pools = usePools()
  const retired = node.serving_status === 'retired'

  const current = node.pools.map((p) => p.id)
  const [picked, setPicked] = useState<string[]>(current)
  const [error, setError] = useState('')
  // 保存成功、列表刷新后节点的权限组变了，把选中值跟过去
  const currentKey = [...current].sort().join(',')
  const [lastKey, setLastKey] = useState(currentKey)
  if (lastKey !== currentKey) {
    setLastKey(currentKey)
    setPicked(current)
    setError('')
  }

  const changed = !sameIds(picked, current)

  const save = useMutation({
    mutationFn: () =>
      api.request(`v1/nodes/${node.id}`, adminNodeSchema, {
        method: 'PATCH',
        body: { row_version: node.row_version, pool_ids: picked },
      }),
    onSuccess: () => {
      const names = (pools.data ?? []).filter((p) => picked.includes(p.id)).map((p) => p.name)
      toast(names.length > 0 ? `已改到权限组「${names.join('、')}」，约 30 秒内下发` : '已移出全部权限组，约 30 秒内下发')
      void invalidate()
    },
    onError: (e) => {
      // 别人先改了整行：刷新到最新让用户确认后再保存
      if (isApiError(e, 'conflict') && e.fields.row_version) {
        toast('节点已被其他人修改，已刷新到最新；请确认后再保存', 'danger')
        void invalidate()
        return
      }
      if (isApiError(e) && e.status === 422 && e.fields.pool_ids) {
        setError(e.fields.pool_ids)
        return
      }
      fail(e)
    },
  })

  const submit = () => {
    if (picked.length === 0 && node.serving_status === 'active') {
      setError(NO_POOL_HINT)
      return
    }
    save.mutate()
  }

  return (
    <Card>
      <div className={css.cardTitleRow}>
        <div className={css.sectionTitle}>权限组</div>
      </div>
      <div className={css.cardDesc}>节点可以同时属于多个权限组，只服务绑定了其中任一组的套餐；不在任何权限组里的节点不服务任何用户。</div>
      <div>
        <PoolPicker
          pools={pools.data ?? []}
          value={picked}
          hint={NO_POOL_HINT}
          error={error}
          disabled={retired || save.isPending}
          onChange={(next) => {
            setPicked(next)
            setError('')
          }}
        />
        <div className={css.formFooter}>
          <Button size="sm" variant="primary" busy={save.isPending} disabled={!changed || retired} onClick={submit}>
            保存
          </Button>
        </div>
      </div>
    </Card>
  )
}
