import { Add01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { formatDateTime } from '../../../core/format'
import { navigate } from '../../../core/router'
import { useNow } from '../../../core/useNow'
import { RowMenu } from '../../../components/ui/row-menu'
import { useApi } from '../../../shell/runtime'
import { Button, Card, ConfirmModal, Empty, Input, Modal, QueryView, Segmented, Table, Tag, Time, useToast } from '../../../ui'
import { Callout, CopyButton, EmptyArt, PageActions, RadioCards } from '../../kit'
import { useSwitches } from '../security/queries'
import {
  apiTokenCreatedSchema,
  apiTokenListSchema,
  apiTokenRevoked,
  checkApiTokenForm,
  claudeCodeCommand,
  DAY_OPTIONS,
  jsonConfig,
  mcpUrl,
  SCOPE_LABEL,
  sortTokens,
  tokenState,
  type ApiToken,
  type ApiTokenBody,
  type ApiTokenCreated,
  type ApiTokenScope,
  type TokenState,
} from './ai-tokens'
import { SK, useFailure } from './queries'
import css from './ai.module.css'

const RELEASE = 'release.admin.mcp'
const TOKENS_KEY = [...SK, 'api-tokens'] as const
const STATE_VIEW: Record<TokenState, { label: string; tone: 'ok' | 'neutral' }> = {
  live: { label: '使用中', tone: 'ok' },
  expired: { label: '已过期', tone: 'neutral' },
  revoked: { label: '已吊销', tone: 'neutral' },
}

/** 设置 › AI 运维：给 AI 客户端建令牌，经 MCP 调后台。发布开关关着时只给一句和去打开的入口 */
export function AiTab() {
  const switches = useSwitches()
  const row = switches.data?.find((s) => s.code === RELEASE)
  // 与 Go 的 SwitchEnabled 同口径：缺行按开着算
  if (row && !row.enabled) {
    return (
      <Callout action={<Button variant="secondary" size="sm" onClick={() => navigate('/system/switches')}>去打开</Button>}>
        AI 运维（MCP）还没打开：在「降级开关」里打开后才能建令牌。
      </Callout>
    )
  }
  return <TokensView />
}

function TokensView() {
  const api = useApi()
  const tokens = useQuery({ queryKey: TOKENS_KEY, queryFn: ({ signal }) => api.get('v1/api-tokens', apiTokenListSchema, { signal }) })
  const [creating, setCreating] = useState(false)
  const [created, setCreated] = useState<ApiTokenCreated | null>(null)
  const url = mcpUrl(window.location.href)
  return (
    <>
      <PageActions>
        <Button variant="primary" icon={Add01Icon} onClick={() => setCreating(true)}>
          新建令牌
        </Button>
      </PageActions>
      <div className={css.form} data-focus="ai">
        <Callout action={<CopyButton value={url} label="复制 MCP 地址" />}>
          MCP 地址 <span className={css.mono}>{url}</span>
        </Callout>
        <QueryView query={tokens} rows={3} empty={null}>
          {(list) => <TokenTable rows={list.tokens} onCreate={() => setCreating(true)} />}
        </QueryView>
      </div>
      <CreateModal
        open={creating}
        maxDays={tokens.data?.max_days ?? 90}
        onClose={() => setCreating(false)}
        onCreated={(res) => {
          setCreating(false)
          setCreated(res)
        }}
      />
      <RevealModal created={created} url={url} onClose={() => setCreated(null)} />
    </>
  )
}

function TokenTable({ rows, onCreate }: { rows: readonly ApiToken[]; onCreate: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const client = useQueryClient()
  const now = useNow()
  const [revoking, setRevoking] = useState<ApiToken | null>(null)
  const revoke = useMutation({
    mutationFn: (t: ApiToken) => api.delete(`v1/api-tokens/${t.id}`, apiTokenRevoked),
    onSettled: () => void client.invalidateQueries({ queryKey: TOKENS_KEY }),
  })

  if (rows.length === 0) {
    return (
      <Empty
        bare
        icon={<EmptyArt module="system" />}
        title="还没有令牌"
        description="建一个令牌交给 Claude Code、Cursor 这类 AI 客户端，它就能查看和管理后台。"
        action={<Button onClick={onCreate}>新建令牌</Button>}
      />
    )
  }

  const confirmRevoke = async () => {
    if (!revoking) return
    const t = revoking
    try {
      await revoke.mutateAsync(t)
      toast(`已吊销「${t.name}」`)
    } catch (e) {
      fail(e)
    } finally {
      setRevoking(null)
    }
  }

  return (
    <Card flush>
      <Table
        label="AI 运维令牌"
        rows={sortTokens(rows, now)}
        rowKey={(r) => r.id}
        columns={[
          {
            key: 'name',
            header: '名称',
            render: (r) => (
              <>
                {r.name} <span className={css.muted}>…{r.tail}</span>
                <span className={css.sub}>{r.owner_email}</span>
                <span className={`${css.sub} m-only`}>
                  {SCOPE_LABEL[r.scope]} · {formatDateTime(r.expires_at)} 到期
                </span>
              </>
            ),
          },
          {
            key: 'scope',
            header: '权限',
            hideOnMobile: true,
            render: (r) => <Tag tone={r.scope === 'write' ? 'warn' : 'neutral'}>{SCOPE_LABEL[r.scope]}</Tag>,
          },
          { key: 'expires', header: '到期', hideOnMobile: true, render: (r) => <Time at={r.expires_at} variant="absolute" /> },
          {
            key: 'used',
            header: '最近使用',
            hideOnMobile: true,
            render: (r) => (r.last_used_at === null ? <span className={css.muted}>从未使用</span> : <Time at={r.last_used_at} now={now} />),
          },
          {
            key: 'state',
            header: '状态',
            render: (r) => {
              const v = STATE_VIEW[tokenState(r, now)]
              return <Tag tone={v.tone}>{v.label}</Tag>
            },
          },
          {
            key: 'actions',
            header: '',
            align: 'right',
            render: (r) =>
              tokenState(r, now) === 'live' ? (
                <RowMenu name={r.name} entries={[{ key: 'revoke', label: '吊销', danger: true, onSelect: () => setRevoking(r) }]} />
              ) : null,
          },
        ]}
      />
      <ConfirmModal
        open={revoking !== null}
        title={revoking ? `吊销「${revoking.name}」？` : ''}
        body="用它的 AI 客户端立即断开，不能恢复。"
        confirmLabel="吊销"
        tone="danger"
        onConfirm={confirmRevoke}
        onCancel={() => setRevoking(null)}
      />
    </Card>
  )
}

type Fields = Partial<Record<'name' | 'scope' | 'days', string>>

const SCOPE_OPTIONS: { value: ApiTokenScope; title: string; description: string }[] = [
  { value: 'read', title: '只读', description: '只能查看，适合巡检与排查' },
  { value: 'write', title: '可写', description: '能改设置、处理用户与订单' },
  { value: 'support', title: '客服', description: '自动回复待处理的工单，碰不到其他后台功能' },
]

function CreateModal({ open, maxDays, onClose, onCreated }: { open: boolean; maxDays: number; onClose: () => void; onCreated: (r: ApiTokenCreated) => void }) {
  const api = useApi()
  const fail = useFailure()
  const client = useQueryClient()
  const [name, setName] = useState('')
  const [scope, setScope] = useState<ApiTokenScope>('read')
  const [days, setDays] = useState('30')
  const [errors, setErrors] = useState<Fields>({})
  const create = useMutation({
    mutationFn: (body: ApiTokenBody) => api.post('v1/api-tokens', apiTokenCreatedSchema, { body }),
    onSuccess: () => void client.invalidateQueries({ queryKey: TOKENS_KEY }),
  })
  const dayOptions = DAY_OPTIONS.filter((d) => d <= maxDays).map((d) => ({ value: String(d), label: `${d} 天` }))

  const reset = () => {
    setName('')
    setScope('read')
    setDays('30')
    setErrors({})
  }
  const close = () => {
    if (create.isPending) return
    reset()
    onClose()
  }
  const submit = () => {
    const out = checkApiTokenForm({ name, scope, days: Number(days) })
    if (!out.ok) {
      setErrors(out.fields)
      return
    }
    setErrors({})
    create.mutate(out.body, {
      onSuccess: (res) => {
        reset()
        onCreated(res)
      },
      onError: (e) => {
        if (isApiError(e) && e.status === 422) {
          setErrors({ name: e.fields.name, scope: e.fields.scope, days: e.fields.days })
          return
        }
        fail(e)
      },
    })
  }

  return (
    <Modal
      open={open}
      onClose={close}
      title="新建 AI 运维令牌"
      size="md"
      actions={
        <>
          <Button variant="secondary" onClick={close} disabled={create.isPending}>
            取消
          </Button>
          <Button onClick={submit} busy={create.isPending} disabled={create.isPending}>
            创建令牌
          </Button>
        </>
      }
    >
      <div className={css.form}>
        <Input
          label="名称"
          placeholder="如 Claude Code、巡检脚本"
          value={name}
          error={errors.name}
          onChange={(e) => {
            setName(e.target.value)
            if (errors.name) setErrors((p) => ({ ...p, name: undefined }))
          }}
        />
        <RadioCards label="权限" options={SCOPE_OPTIONS} value={scope} onChange={setScope} />
        <Segmented label="有效期" options={dayOptions} value={days} onChange={setDays} />
        {errors.days && (
          <p className={css.muted} role="alert">
            {errors.days}
          </p>
        )}
      </div>
    </Modal>
  )
}

const REVEAL_NOTE: Readonly<Record<ApiTokenScope, string>> = {
  read: '',
  write: '这是可写令牌，拿到它就能改后台。',
  support: '这是客服令牌，拿到它就能以客服身份直接回复客户。',
}

/** 新建成功后的一次性展示：明文只在这一次，所以不许点遮罩或按 Esc 关掉 */
function RevealModal({ created, url, onClose }: { created: ApiTokenCreated | null; url: string; onClose: () => void }) {
  return (
    <Modal
      open={created !== null}
      onClose={onClose}
      title={created ? `令牌「${created.token.name}」已创建` : ''}
      size="lg"
      dismissible={false}
      actions={<Button onClick={onClose}>我已保存，关闭</Button>}
    >
      {created && (
        <div className={css.reveal}>
          <p className={css.once} role="alert">
            只显示这一次，关闭后无法再查看。{REVEAL_NOTE[created.token.scope]}
          </p>
          <RevealValue label="令牌" value={created.secret} />
          <RevealValue label="Claude Code" value={claudeCodeCommand(url, created.secret)} />
          <RevealValue label="Cursor 等（JSON 配置）" value={jsonConfig(url, created.secret)} />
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
