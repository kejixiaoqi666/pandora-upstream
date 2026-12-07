import { useMutation, useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, Card, ConfirmModal, Input, Menu, QueryView, Table, useToast } from '../../../ui'
import { checkCoverForm, coverHostDeletedSchema, coverHostListSchema, coverHostSchema, existingCover, type CoverHost } from './cover-form'
import { SUB_KEY, useFailure, useInvalidateSubscription } from './subscription-queries'
import css from './CoverHosts.module.css'
import subCss from './subscription.module.css'

/** 订阅里用伪装域名代替入口 IP：真实地址只由订阅链接下的私有 DoH 解析（后端 node_cover_hosts） */
export function CoverHosts() {
  const api = useApi()
  const covers = useQuery({
    queryKey: [...SUB_KEY, 'cover-hosts'],
    queryFn: ({ signal }) => api.get('v1/node-cover-hosts', coverHostListSchema, { signal }),
  })
  return (
    <QueryView query={covers} rows={3} empty={null}>
      {(list) => <CoverHostsView list={list} />}
    </QueryView>
  )
}

function CoverHostsView({ list }: { list: CoverHost[] }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateSubscription()
  const [address, setAddress] = useState('')
  const [cover, setCover] = useState('')
  const [errors, setErrors] = useState<{ address?: string; cover_host?: string }>({})
  const [removing, setRemoving] = useState<CoverHost | null>(null)

  const save = useMutation({
    mutationFn: (v: { address: string; coverHost: string }) =>
      api.put(`v1/node-cover-hosts/${v.address}`, coverHostSchema, { body: { cover_host: v.coverHost } }),
    onSuccess: () => invalidate(),
  })
  const remove = useMutation({
    mutationFn: (c: CoverHost) => api.delete(`v1/node-cover-hosts/${c.address}`, coverHostDeletedSchema),
    onSuccess: () => invalidate(),
  })

  const submit = () => {
    const out = checkCoverForm(address, cover)
    if (!out.ok) {
      setErrors(out.errors)
      return
    }
    setErrors({})
    const before = existingCover(list, out.address)
    save.mutate(
      { address: out.address, coverHost: out.coverHost },
      {
        onSuccess: () => {
          toast(
            before
              ? `${out.address} 的伪装域名已改成 ${out.coverHost}，已拉取过订阅的客户端要更新订阅才能连上`
              : `${out.address} 已设伪装域名 ${out.coverHost}，之后拉取的订阅里这个地址的节点会写成它`,
          )
          setAddress('')
          setCover('')
        },
        onError: (e) => fail(e, (fields) => setErrors({ address: fields.address, cover_host: fields.cover_host })),
      },
    )
  }

  // 移除会让订阅里这个地址改回写真实 IP，影响所有用户，先长按确认（12-06 定）；toast 仍带「撤销」= 用原值再保存一次
  const removeNow = async (target: CoverHost) => {
    try {
      await remove.mutateAsync(target)
      toast(`已移除 ${target.address} 的伪装域名，订阅里这个地址改回写真实地址`, 'ok', {
        action: {
          label: '撤销',
          onClick: () =>
            save.mutate(
              { address: target.address, coverHost: target.cover_host },
              { onSuccess: () => toast(`已撤销，${target.address} 的伪装域名恢复为 ${target.cover_host}`), onError: (e) => fail(e) },
            ),
        },
      })
    } catch (e) {
      fail(e)
    }
  }

  const busy = save.isPending || remove.isPending
  const onKey = (e: React.KeyboardEvent) => {
    if (e.key === 'Enter') {
      e.preventDefault()
      submit()
    }
  }

  return (
    <Card title="伪装域名" subtitle="只对 Clash Meta 与 sing-box 生效" flush>
      <div className={css.addRow}>
        <Input
          aria-label="入口地址"
          mono
          size="sm"
          placeholder="入口 IP 或域名"
          value={address}
          disabled={busy}
          error={errors.address}
          fieldClassName={css.addrInput}
          onChange={(e) => {
            setAddress(e.target.value)
            if (errors.address) setErrors({ ...errors, address: undefined })
          }}
          onKeyDown={onKey}
        />
        <Input
          aria-label="伪装域名"
          mono
          size="sm"
          placeholder="cdn.example.com"
          value={cover}
          disabled={busy}
          error={errors.cover_host}
          fieldClassName={css.coverInput}
          onChange={(e) => {
            setCover(e.target.value)
            if (errors.cover_host) setErrors({ ...errors, cover_host: undefined })
          }}
          onKeyDown={onKey}
        />
        <Button size="sm" disabled={busy} busy={save.isPending} onClick={submit}>
          保存
        </Button>
      </div>
      <Table
        label="伪装域名"
        rows={list}
        rowKey={(r) => r.address}
        empty="还没有伪装域名，订阅里写的是节点的真实地址。"
        columns={[
          { key: 'address', header: '入口地址', mono: true, hideOnMobile: true, render: (r) => r.address },
          {
            key: 'cover',
            header: '伪装域名',
            mono: true,
            render: (r) => (
              <span className={css.cover}>
                {r.cover_host}
                <span className={`${css.addrSub} m-only`}>{r.address}</span>
              </span>
            ),
          },
          {
            key: 'actions',
            header: '',
            align: 'right',
            render: (r) => (
              <Menu
                label={`${r.address} 的操作`}
                triggerLabel={`${r.address} 的操作`}
                triggerClassName={subCss.rowMenu}
                trigger={<span aria-hidden="true">⋯</span>}
                entries={[{ key: 'remove', label: '移除', danger: true, disabled: busy, onSelect: () => setRemoving(r) }]}
              />
            ),
          },
        ]}
      />
      <ConfirmModal
        open={removing !== null}
        tone="danger"
        title={`移除 ${removing?.address ?? ''} 的伪装域名？`}
        body="订阅里这个地址改回写真实地址，用户更新订阅后就能看到入口 IP。"
        confirmLabel="移除"
        onConfirm={async () => {
          if (removing) await removeNow(removing)
          setRemoving(null)
        }}
        onCancel={() => setRemoving(null)}
      />
    </Card>
  )
}
