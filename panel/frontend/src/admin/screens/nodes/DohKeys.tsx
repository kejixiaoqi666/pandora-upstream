import { useMutation, useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { isApiError } from '../../../core/api'
import { useApi } from '../../../shell/runtime'
import { Button, Card, ConfirmModal, Input, Modal, QueryView, Table, Tag, useToast } from '../../../ui'
import { CopyButton } from '../../kit'
import {
  checkDohKeyForm,
  dohKeyCreatedSchema,
  dohKeyListSchema,
  dohKeyRevoked,
  dohKeySchema,
  hintText,
  lastUsedText,
  NOTE_MAX,
  type DohKey,
  type DohKeyBody,
  type DohKeyCreated,
  type DohKeyList,
} from './dohKeyModel'
import { SUB_KEY, useFailure, useInvalidateSubscription } from './subscriptionQueries'
import nodesCss from './nodes.module.css'
import css from './DohKeys.module.css'

/** 订阅下发页的「DoH 密钥」卡：站点级密钥，借给别的机场或自用，各自限额、可随时吊销 */
export function DohKeys() {
  const api = useApi()
  const keys = useQuery({
    queryKey: [...SUB_KEY, 'doh-keys'],
    queryFn: ({ signal }) => api.get('v1/doh-keys', dohKeyListSchema, { signal }),
  })
  return (
    <QueryView query={keys} rows={3} empty={null}>
      {(list) => <DohKeysView list={list} />}
    </QueryView>
  )
}

type Fields = Partial<Record<'label' | 'note' | 'limit_per_hour', string>>

function DohKeysView({ list }: { list: DohKeyList }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateSubscription()
  const max = list.limit.max
  const [label, setLabel] = useState('')
  const [note, setNote] = useState('')
  const [limit, setLimit] = useState('')
  const [errors, setErrors] = useState<Fields>({})
  const [alert, setAlert] = useState<string | undefined>()
  const [revealed, setRevealed] = useState<DohKeyCreated | null>(null)
  const [editing, setEditing] = useState<DohKey | null>(null)
  const [revoking, setRevoking] = useState<DohKey | null>(null)

  const create = useMutation({
    mutationFn: (body: DohKeyBody) => api.post('v1/doh-keys', dohKeyCreatedSchema, { body }),
    onSuccess: () => void invalidate(),
  })
  const revoke = useMutation({
    mutationFn: (k: DohKey) => api.post(`v1/doh-keys/${k.id}/revoke`, dohKeyRevoked),
    onSuccess: () => void invalidate(),
  })

  /** 422 把字段错误标到输入框，409（重名等）显示在新建行下方，其余交给 useFailure */
  const onWriteError = (e: unknown, setFieldErrors: (f: Fields) => void) => {
    if (isApiError(e) && e.status === 422) {
      const f = e.fields
      setFieldErrors({ label: f.label, note: f.note, limit_per_hour: f.limit_per_hour })
      return
    }
    if (isApiError(e) && e.status === 409) {
      setAlert(e.message)
      return
    }
    fail(e)
  }

  const add = () => {
    const out = checkDohKeyForm({ label, note, limit }, max)
    if (!out.ok) {
      setErrors(out.fields)
      return
    }
    setErrors({})
    setAlert(undefined)
    create.mutate(out.body, {
      onSuccess: (res) => {
        setRevealed(res)
        setLabel('')
        setNote('')
        setLimit('')
      },
      onError: (e) => onWriteError(e, setErrors),
    })
  }

  const confirmRevoke = async () => {
    if (!revoking) return
    const k = revoking
    setAlert(undefined)
    try {
      await revoke.mutateAsync(k)
      toast(`已吊销「${k.label}」，下一次查询起不再应答`)
    } catch (e) {
      fail(e)
    } finally {
      setRevoking(null)
    }
  }

  return (
    <Card title="DoH 密钥" subtitle="站点级：自用或借给别的机场，只能解析伪装域名，各自限额、可随时吊销" flush>
      <div className={css.addRow}>
        <Input
          aria-label="密钥名称"
          size="sm"
          placeholder="名称，如 示例云、迅联"
          value={label}
          disabled={create.isPending}
          error={errors.label}
          fieldClassName={css.addName}
          onChange={(e) => {
            setLabel(e.target.value)
            if (errors.label) setErrors((p) => ({ ...p, label: undefined }))
          }}
        />
        <Input
          aria-label="备注"
          size="sm"
          placeholder="备注（选填）"
          value={note}
          disabled={create.isPending}
          error={errors.note}
          fieldClassName={css.addNote}
          onChange={(e) => {
            setNote(e.target.value)
            if (errors.note) setErrors((p) => ({ ...p, note: undefined }))
          }}
        />
        <Input
          aria-label="每小时查询上限"
          mono
          size="sm"
          inputMode="numeric"
          placeholder={`每小时上限，缺省 ${list.limit.default}`}
          value={limit}
          disabled={create.isPending}
          error={errors.limit_per_hour}
          fieldClassName={css.addLimit}
          onChange={(e) => {
            setLimit(e.target.value)
            if (errors.limit_per_hour) setErrors((p) => ({ ...p, limit_per_hour: undefined }))
          }}
          onKeyDown={(e) => {
            if (e.key === 'Enter') {
              e.preventDefault()
              add()
            }
          }}
        />
        <Button size="sm" disabled={create.isPending} busy={create.isPending} onClick={add}>
          新建密钥
        </Button>
      </div>
      {alert && (
        <div className={css.alertWrap}>
          <div className={nodesCss.errorBox} role="alert">
            {alert}
          </div>
        </div>
      )}
      <Table
        label="DoH 密钥"
        rows={list.items}
        rowKey={(r) => r.id}
        empty="还没有密钥。新建一把，把它的链接填进客户端的 DNS 设置里。"
        columns={[
          {
            key: 'label',
            header: '名称',
            render: (row) => (
              <>
                {row.label} <span className={css.muted}>{hintText(row.hint)}</span>
                {row.note !== '' && <span className={css.sub}>{row.note}</span>}
                <span className={`${css.sub} m-only`}>
                  每小时 {row.limit_per_hour} 次 · {lastUsedText(row.last_used_at)}
                </span>
              </>
            ),
          },
          {
            key: 'limit',
            header: '每小时上限',
            mono: true,
            hideOnMobile: true,
            render: (row) => row.limit_per_hour,
          },
          {
            key: 'used',
            header: '最近使用',
            hideOnMobile: true,
            render: (row) => <span className={row.last_used_at === null ? css.muted : undefined}>{lastUsedText(row.last_used_at)}</span>,
          },
          {
            key: 'status',
            header: '状态',
            render: (row) => <Tag tone={row.active ? 'ok' : 'neutral'}>{row.active ? '使用中' : '已吊销'}</Tag>,
          },
          {
            key: 'actions',
            header: '',
            align: 'right',
            render: (row) =>
              row.active ? (
                <span className={css.rowActs}>
                  <Button size="sm" variant="link" onClick={() => setEditing(row)}>
                    编辑
                  </Button>
                  <Button size="sm" variant="link" onClick={() => setRevoking(row)}>
                    吊销
                  </Button>
                </span>
              ) : null,
          },
        ]}
      />
      <RevealModal created={revealed} onClose={() => setRevealed(null)} />
      <EditModal key={editing?.id ?? 'none'} target={editing} max={max} onClose={() => setEditing(null)} />
      <ConfirmModal
        open={revoking !== null}
        title={revoking ? `吊销「${revoking.label}」？` : ''}
        body="吊销后立即生效：用这把密钥的客户端下一次 DNS 查询就解析失败，节点域名连不上；不能恢复，要再用只能新建一把。"
        confirmLabel="吊销"
        tone="danger"
        onConfirm={confirmRevoke}
        onCancel={() => setRevoking(null)}
      />
    </Card>
  )
}

/** 新建成功后的一次性展示：关掉就再也看不到明文（库里只存哈希），所以不许点遮罩或按 Esc 关闭 */
function RevealModal({ created, onClose }: { created: DohKeyCreated | null; onClose: () => void }) {
  return (
    <Modal
      open={created !== null}
      onClose={onClose}
      title={created ? `密钥「${created.key.label}」已创建` : ''}
      size="md"
      dismissible={false}
      actions={<Button onClick={onClose}>我已保存，关闭</Button>}
    >
      {created && (
        <div className={css.reveal}>
          <p className={css.once} role="alert">
            这是唯一一次看到完整密钥和链接的机会，关闭后无法再查看，只能吊销后新建。
          </p>
          {created.url === '' ? (
            <p className={css.muted}>还没有配置 DoH 对外地址（subscription.doh_base_url），链接要自己用下面的密钥拼：对外地址/订阅前缀/密钥/dns-query。</p>
          ) : (
            <RevealValue label="DoH 链接" value={created.url} />
          )}
          {created.backups.map((b, i) => (
            <RevealValue key={b} label={`备用链接 ${i + 1}`} value={b} />
          ))}
          <RevealValue label="密钥" value={created.token} />
        </div>
      )}
    </Modal>
  )
}

function RevealValue({ label, value }: { label: string; value: string }) {
  return (
    <div className={css.value}>
      <span className={css.valueLabel}>{label}</span>
      <div className={css.valueRow}>
        <pre className={css.valueText}>{value}</pre>
        <CopyButton value={value} label={`复制${label}`} />
      </div>
    </div>
  )
}

/** 改每小时上限与备注；名称建好后不改（要换名就新建、吊销旧的） */
function EditModal({ target, max, onClose }: { target: DohKey | null; max: number; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateSubscription()
  const [note, setNote] = useState(target?.note ?? '')
  const [limit, setLimit] = useState(target ? String(target.limit_per_hour) : '')
  const [errors, setErrors] = useState<Fields>({})
  const save = useMutation({
    mutationFn: (v: { id: string; body: DohKeyBody }) =>
      api.request(`v1/doh-keys/${v.id}`, dohKeySchema, { method: 'PATCH', body: { note: v.body.note, limit_per_hour: v.body.limit_per_hour } }),
    onSuccess: () => void invalidate(),
  })

  const submit = () => {
    if (!target) return
    const out = checkDohKeyForm({ label: target.label, note, limit }, max, true)
    if (!out.ok) {
      setErrors(out.fields)
      return
    }
    setErrors({})
    save.mutate(
      { id: target.id, body: out.body },
      {
        onSuccess: () => {
          toast(`已更新「${target.label}」`)
          onClose()
        },
        onError: (e) => {
          if (isApiError(e) && e.status === 422) {
            setErrors({ note: e.fields.note, limit_per_hour: e.fields.limit_per_hour })
            return
          }
          // 409：密钥刚被吊销，关掉弹窗让列表刷新后显示最新状态
          if (isApiError(e) && e.status === 409) {
            toast(e.message)
            void invalidate()
            onClose()
            return
          }
          fail(e)
        },
      },
    )
  }

  return (
    <Modal
      open={target !== null}
      onClose={onClose}
      title={target ? `编辑「${target.label}」` : ''}
      size="sm"
      actions={
        <>
          <Button variant="secondary" onClick={onClose} disabled={save.isPending}>
            取消
          </Button>
          <Button onClick={submit} busy={save.isPending} disabled={save.isPending}>
            保存
          </Button>
        </>
      }
    >
      <div className={css.editForm}>
        <Input
          label="每小时查询上限"
          mono
          inputMode="numeric"
          hint={`1–${max} 的整数；超过后这把密钥当小时回 429`}
          value={limit}
          error={errors.limit_per_hour}
          onChange={(e) => setLimit(e.target.value)}
        />
        <Input
          label="备注"
          hint={`选填，最多 ${NOTE_MAX} 字`}
          value={note}
          error={errors.note}
          onChange={(e) => setNote(e.target.value)}
        />
      </div>
    </Modal>
  )
}
