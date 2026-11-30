import { Copy01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { navigate, useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, Input, Modal, useToast } from '../../../ui'
import css from './detail.module.css'
import x from './infra.module.css'
import { copyBlock, copyBody, copyNameProblem, nodeCopiedToast } from './logic'
import { useFailure, useIntentKey, useInvalidateNodes } from './queries'
import { adminNodeSchema, type NodeRow } from './schemas'

/**
 * 详情页头部的「复制节点」：照 Xboard 复制协议参数、权限组、倍率与时段倍率、标签、流量上限，留在原服务器、
 * 地址照抄、端口由后端挑一个空的，复制出来是隐藏的；中转不带。成功后回到列表，新行就在眼前。
 */
export function NodeCopyAction({ node }: { node: NodeRow }) {
  const [open, setOpen] = useState(false)
  const block = copyBlock(node)
  return (
    <>
      <Button size="sm" variant="secondary" icon={Copy01Icon} disabled={block !== null} title={block ?? undefined} onClick={() => setOpen(true)}>
        复制节点
      </Button>
      <NodeCopyDialog node={node} open={open} onClose={() => setOpen(false)} />
    </>
  )
}

/** 复制节点的弹窗本体：详情页头的按钮与节点列表的行菜单共用，由调用方管开合 */
export function NodeCopyDialog({ node, open, onClose }: { node: NodeRow; open: boolean; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const location = useHashLocation()
  const intent = useIntentKey()
  const [name, setName] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})

  const copy = useMutation({
    mutationFn: (body: ReturnType<typeof copyBody>) =>
      api.post(`v1/nodes/${node.id}/copy`, adminNodeSchema, { body, idempotencyKey: intent.keyFor([node.id, body]) }),
    onSuccess: (r) => {
      intent.reset()
      toast(nodeCopiedToast(r.name, r.server_id != null))
      onClose()
      void invalidate()
      // 从详情页复制时回到列表（带上原来的筛选）；在列表里复制就留在原地
      if (location.path.split('/').length > 3) {
        const query: Record<string, string> = {}
        location.query.forEach((value, key) => {
          if (key !== 'bind') query[key] = value
        })
        navigate('/nodes/nodes', { query })
      }
    },
    onError: (e) => fail(e, { fields: setErrors, intent }),
  })

  const close = () => {
    if (copy.isPending) return
    onClose()
    setName('')
    setErrors({})
  }
  const submit = () => {
    const problem = copyNameProblem(name)
    setErrors(problem ? { name: problem } : {})
    if (problem) return
    copy.mutate(copyBody(name))
  }

  return (
    <>
      <Modal open={open} onClose={close} size="md" title={`复制节点 · ${node.name}`}>
        <div className={css.stack}>
          <p className={css.faint}>
            协议参数（含密钥）、权限组、倍率、标签和流量上限会一起复制，留在原服务器、端口自动挑空的；中转不带，复制出来是隐藏的。
          </p>
          <Input
            label="新节点名称"
            value={name}
            placeholder={`留空自动取「${node.name} 副本」`}
            error={errors.name}
            disabled={copy.isPending}
            data-autofocus=""
            onChange={(e) => {
              setName(e.target.value)
              setErrors({})
            }}
          />
          <div className={x.editModalActions}>
            <Button size="dialog" variant="ghost" disabled={copy.isPending} onClick={close}>
              取消
            </Button>
            <Button size="dialog" variant="primary" busy={copy.isPending} onClick={submit}>
              复制
            </Button>
          </div>
        </div>
      </Modal>
    </>
  )
}
