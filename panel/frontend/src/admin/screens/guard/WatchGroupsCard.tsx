import { useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { formatDateTime } from '../../../core/format'
import { noContent } from '../../../core/api'
import { useApi } from '../../../shell/runtime'
import { Button, Card, Checkbox, Input, Menu, Modal, QueryView, Table, Tag, TextArea, Toolbar, useToast, type TableColumn } from '../../../ui'
import { GK, useFailure, useIntentKey, useInvalidateGuard } from './queries'
import { baitsText, joinResultText, localToRFC3339, parseBaits, parseUIDs } from './watchLogic'
import {
  watchGroupSchema,
  watchGroupsResponse,
  watchJoinResponse,
  watchMembersResponse,
  watchPreviewResponse,
  watchPromoteResponse,
  watchReleaseResponse,
  watchSplitResponse,
  type WatchCandidate,
  type WatchGroup,
  type WatchMember,
} from './watchSchemas'
import css from './guard.module.css'

type Dialog = { kind: 'create' } | { kind: 'window' } | { kind: 'baits' | 'add' | 'members' | 'close'; group: WatchGroup } | null

function useWatchGroups() {
  const api = useApi()
  return useQuery({
    queryKey: [...GK, 'watch-groups'],
    queryFn: ({ signal }) => api.get('v1/guard/watch-groups', watchGroupsResponse, { signal }),
  })
}

/** 观察组：换域名后再次被墙，把这段时间更新过订阅的人隔离进观察组，各组下发不同诱饵；哪组诱饵被封就是哪组，查清后把正常用户放回、确定的升内鬼组 */
export function WatchGroupsCard() {
  const list = useWatchGroups()
  const [dialog, setDialog] = useState<Dialog>(null)
  const enabled = list.data?.enabled ?? false
  const columns: TableColumn<WatchGroup>[] = [
    { key: 'name', header: '观察组', render: (g) => <span className={css.ellipsis} title={g.note || undefined}>{g.name}</span> },
    { key: 'members', header: '订阅数', width: '80px', render: (g) => g.members },
    { key: 'baits', header: '诱饵', width: '80px', render: (g) => (g.baits.length ? <Tag tone="info">{g.baits.length} 条</Tag> : <Tag tone="warn">未配</Tag>) },
    { key: 'note', header: '备注', hideOnMobile: true, render: (g) => <span className={`${css.ellipsis} ${css.muted}`} title={g.note || undefined}>{g.note || '—'}</span> },
    { key: 'at', header: '建组时间', width: '168px', hideOnMobile: true, render: (g) => <span className={css.time}>{formatDateTime(g.created_at)}</span> },
    {
      key: 'actions',
      header: '',
      width: '56px',
      align: 'right',
      render: (g) => (
        <Menu
          label={`${g.name} 的操作`}
          triggerLabel={`${g.name} 的操作`}
          triggerClassName={css.menuTrigger}
          trigger={<span aria-hidden="true">⋯</span>}
          align="end"
          entries={[
            { kind: 'item', key: 'members', label: '成员（放回 / 升内鬼组）', onSelect: () => setDialog({ kind: 'members', group: g }) },
            { kind: 'item', key: 'add', label: '按订阅号加入', onSelect: () => setDialog({ kind: 'add', group: g }) },
            { kind: 'item', key: 'baits', label: '配置诱饵', onSelect: () => setDialog({ kind: 'baits', group: g }) },
            { kind: 'item', key: 'close', label: '关闭这组', danger: true, onSelect: () => setDialog({ kind: 'close', group: g }) },
          ]}
        />
      ),
    },
  ]
  const close = () => setDialog(null)
  return (
    <div className={css.stack}>
      {list.data && !enabled && <p className={css.faint}>观察组暂停中：不下发诱饵、不能入组。到「防御 → 设置」的降级开关里关掉「暂停观察组诱饵」。</p>}
      <Toolbar
        end={
          <>
            <Button onClick={() => setDialog({ kind: 'window' })} disabled={!enabled}>
              按时间窗查人
            </Button>
            <Button variant="primary" onClick={() => setDialog({ kind: 'create' })}>
              新建观察组
            </Button>
          </>
        }
      >
        <h3 className={css.sectionTitle}>观察组</h3>
      </Toolbar>
      <Card flush>
        <QueryView query={list} rows={3} isEmpty={(d) => d.groups.length === 0} empty={<p className={css.reasonRow}><span className={css.muted}>还没有观察组。</span></p>}>
          {(d) => (
            <Table<WatchGroup>
              label="观察组"
              columns={columns}
              rows={d.groups}
              rowKey={(g) => String(g.id)}
              footer={<span className={css.footText}>组内订阅拉到的线路里，真地址换成本组诱饵；内鬼组账号不吃诱饵。放回后下次拉取拿回真地址</span>}
            />
          )}
        </QueryView>
      </Card>
      {dialog?.kind === 'create' && <CreateModal onClose={close} />}
      {dialog?.kind === 'window' && <WindowModal groups={list.data?.groups ?? []} onClose={close} />}
      {dialog?.kind === 'baits' && <BaitsModal group={dialog.group} onClose={close} />}
      {dialog?.kind === 'add' && <AddModal group={dialog.group} onClose={close} />}
      {dialog?.kind === 'members' && <MembersModal group={dialog.group} onClose={close} />}
      {dialog?.kind === 'close' && <CloseModal group={dialog.group} onClose={close} />}
    </div>
  )
}

function DialogActions({ onClose, busy, label, onSubmit, danger }: { onClose: () => void; busy: boolean; label: string; onSubmit: () => void; danger?: boolean }) {
  return (
    <>
      <Button size="dialog" onClick={onClose} disabled={busy}>
        取消
      </Button>
      <Button size="dialog" variant={danger ? 'danger' : 'primary'} busy={busy} onClick={onSubmit}>
        {label}
      </Button>
    </>
  )
}

function CreateModal({ onClose }: { onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const intent = useIntentKey()
  const [name, setName] = useState('')
  const [note, setNote] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const save = useMutation({
    mutationFn: () => {
      const body = { name: name.trim(), note: note.trim() }
      return api.post('v1/guard/watch-groups', watchGroupSchema, { body, idempotencyKey: intent.keyFor(body) })
    },
    onSuccess: () => {
      intent.reset()
      toast('已建组，记得配置诱饵')
      void invalidate('watch-groups')
      onClose()
    },
    onError: (e) => fail(e, { fields: setErrors, intent }),
  })
  return (
    <Modal open onClose={onClose} title="新建观察组" size={480} actions={<DialogActions onClose={onClose} busy={save.isPending} label="建组" onSubmit={() => save.mutate()} />}>
      <form className={css.form} onSubmit={(e) => { e.preventDefault(); save.mutate() }}>
        <Input label="名称" value={name} onChange={(e) => setName(e.target.value)} error={errors.name} hint="最多 40 个字，开着的组不能重名" />
        <Input label="备注（选填）" value={note} onChange={(e) => setNote(e.target.value)} error={errors.note} />
      </form>
    </Modal>
  )
}

function BaitsModal({ group, onClose }: { group: WatchGroup; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const intent = useIntentKey()
  const [text, setText] = useState(() => baitsText(group.baits))
  const [error, setError] = useState<string | undefined>()
  const save = useMutation({
    mutationFn: () => {
      const parsed = parseBaits(text)
      if (parsed.error) throw new Error(parsed.error)
      const body = { baits: parsed.baits }
      return api.put(`v1/guard/watch-groups/${group.id}/baits`, noContent, { body, idempotencyKey: intent.keyFor([group.id, body]) })
    },
    onSuccess: () => {
      intent.reset()
      toast('诱饵已保存，组内订阅下次拉取生效')
      void invalidate('watch-groups')
      onClose()
    },
    onError: (e) => fail(e, { fields: (f) => setError(f.baits ?? Object.values(f)[0]), intent }),
  })
  const submit = () => {
    const parsed = parseBaits(text)
    setError(parsed.error)
    if (!parsed.error) save.mutate()
  }
  return (
    <Modal open onClose={onClose} title={`${group.name} 的诱饵`} size={560} actions={<DialogActions onClose={onClose} busy={save.isPending} label="保存" onSubmit={submit} />}>
      <form className={css.form} onSubmit={(e) => { e.preventDefault(); submit() }}>
        <TextArea
          label="诱饵（每行：真地址 诱饵地址[:端口]）"
          rows={8}
          value={text}
          onChange={(e) => { setText(e.target.value); setError(undefined) }}
          error={error}
          hint="真地址是线路里现在的地址（域名或 IP）；诱饵指向同一台机器的另一个 IP。每组用不同的诱饵，哪个被封就是哪组"
        />
        <p className={css.faint}>清空后保存＝本组不再换地址。诱饵地址不写进审计。</p>
      </form>
    </Modal>
  )
}

function AddModal({ group, onClose }: { group: WatchGroup; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const intent = useIntentKey()
  const [text, setText] = useState('')
  const [reason, setReason] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const save = useMutation({
    mutationFn: (uids: number[]) => {
      const body = { uids, reason: reason.trim() }
      return api.post(`v1/guard/watch-groups/${group.id}/members`, watchJoinResponse, { body, idempotencyKey: intent.keyFor([group.id, body]) })
    },
    onSuccess: (r) => {
      intent.reset()
      toast(joinResultText(r))
      void invalidate('watch-groups')
      onClose()
    },
    onError: (e) => fail(e, { fields: setErrors, intent }),
  })
  const submit = () => {
    const parsed = parseUIDs(text)
    const err = parsed.error ?? (parsed.uids.length === 0 ? '至少写一个订阅号' : undefined)
    setErrors(err ? { subscriptions: err } : {})
    if (!err) save.mutate(parsed.uids)
  }
  return (
    <Modal open onClose={onClose} title={`把订阅加入 ${group.name}`} size={480} actions={<DialogActions onClose={onClose} busy={save.isPending} label="加入" onSubmit={submit} />}>
      <form className={css.form} onSubmit={(e) => { e.preventDefault(); submit() }}>
        <TextArea label="订阅号" rows={4} value={text} onChange={(e) => setText(e.target.value)} error={errors.subscriptions} hint="订阅列表里的编号，空格、逗号或换行分隔；在别的观察组的会换过来" />
        <Input label="原因（选填，写进审计）" value={reason} onChange={(e) => setReason(e.target.value)} error={errors.reason} />
      </form>
    </Modal>
  )
}

function WindowModal({ groups, onClose }: { groups: WatchGroup[]; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const intent = useIntentKey()
  const [from, setFrom] = useState('')
  const [to, setTo] = useState('')
  const [n, setN] = useState('2')
  const [prefix, setPrefix] = useState('')
  const [reason, setReason] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [rows, setRows] = useState<{ rows: WatchCandidate[]; truncated: boolean } | null>(null)
  const span = () => ({ from: localToRFC3339(from), to: localToRFC3339(to) })
  const preview = useMutation({
    mutationFn: () => api.get('v1/guard/watch-window', watchPreviewResponse, { query: span() }),
    onSuccess: (r) => setRows(r),
    onError: (e) => fail(e, { fields: setErrors }),
  })
  const split = useMutation({
    mutationFn: () => {
      const body = { ...span(), groups: Number(n), name_prefix: prefix.trim(), reason: reason.trim() }
      return api.post('v1/guard/watch-groups/split', watchSplitResponse, { body, idempotencyKey: intent.keyFor(body) })
    },
    onSuccess: (r) => {
      intent.reset()
      toast(`已分成 ${r.groups.length} 组（${r.groups.map((g) => `${g.name} ${g.members} 份`).join('、')}）${r.skipped_insider ? `，内鬼组账号跳过 ${r.skipped_insider}` : ''}；记得给每组配不同的诱饵`)
      void invalidate('watch-groups')
      onClose()
    },
    onError: (e) => fail(e, { fields: setErrors, intent }),
  })
  const runPreview = () => {
    const w = span()
    setErrors(w.from && w.to ? {} : { from: '先选开始和结束时间' })
    if (w.from && w.to) preview.mutate()
  }
  const runSplit = () => {
    const g = Number(n)
    const bad: Record<string, string> = {}
    if (!Number.isInteger(g) || g < 1 || g > 10) bad.groups = '分成 1 到 10 组'
    if (!prefix.trim()) bad.name = '写个名称前缀，例如「12-03 台湾」'
    setErrors(bad)
    if (Object.keys(bad).length === 0) split.mutate()
  }
  const inGroups = rows?.rows.filter((r) => r.group_id).length ?? 0
  const insiders = rows?.rows.filter((r) => r.insider).length ?? 0
  const cols: TableColumn<WatchCandidate>[] = [
    { key: 'uid', header: '订阅号', width: '90px', render: (r) => <span className={css.mono}>{r.uid}</span> },
    { key: 'email', header: '账号', render: (r) => <span className={css.ellipsis}>{r.email || '—'} {r.reseller && <Tag tone="warn">分销</Tag>} {r.insider && <Tag tone="danger">内鬼组</Tag>}</span> },
    { key: 'pulls', header: '拉取', width: '64px', render: (r) => r.pulls },
    { key: 'ips', header: 'IP 数', width: '64px', hideOnMobile: true, render: (r) => r.ips },
    { key: 'group', header: '所在组', width: '120px', hideOnMobile: true, render: (r) => <span className={css.muted}>{r.group_name || '—'}</span> },
  ]
  return (
    <Modal
      open
      onClose={onClose}
      title="按时间窗查人"
      subtitle="换域名之后到再次被墙之间成功拉过订阅的订阅"
      size="lg"
      divided
      actions={<DialogActions onClose={onClose} busy={split.isPending} label="随机均分成新组" onSubmit={runSplit} />}
    >
      <form className={css.form} onSubmit={(e) => { e.preventDefault(); runPreview() }}>
        <div className={css.formRow}>
          <Input label="开始（换域名时）" type="datetime-local" value={from} onChange={(e) => setFrom(e.target.value)} error={errors.from} />
          <Input label="结束（再次被墙时）" type="datetime-local" value={to} onChange={(e) => setTo(e.target.value)} />
          <Button busy={preview.isPending} onClick={runPreview}>
            预览
          </Button>
        </div>
        {rows && (
          <>
            <p className={css.faint}>
              共 {rows.rows.length} 份{rows.truncated ? '（超过 5000 份，只列前 5000，缩短时间窗）' : ''}；已在观察组 {inGroups}，内鬼组账号 {insiders}（均分时跳过）。已有组：{groups.length ? groups.map((g) => g.name).join('、') : '无'}
            </p>
            <Card flush>
              <Table<WatchCandidate> label="时间窗内拉过订阅的订阅" columns={cols} rows={rows.rows.slice(0, 200)} rowKey={(r) => r.subscription_id} footer={rows.rows.length > 200 ? <span className={css.footText}>只显示拉取最多的 200 份</span> : undefined} />
            </Card>
          </>
        )}
        <div className={css.formRow}>
          <Input label="分成几组" type="number" min={1} max={10} value={n} onChange={(e) => setN(e.target.value)} error={errors.groups} />
          <Input label="名称前缀" value={prefix} onChange={(e) => setPrefix(e.target.value)} error={errors.name} hint="新组名为「前缀-1」「前缀-2」…" />
        </div>
        <Input label="原因（选填，写进审计）" value={reason} onChange={(e) => setReason(e.target.value)} error={errors.reason} />
        <p className={css.faint}>随机打乱后均分，已在别的观察组的一起换过来。组数多些，查完更好拆。</p>
      </form>
    </Modal>
  )
}

function MembersModal({ group, onClose }: { group: WatchGroup; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const intent = useIntentKey()
  const list = useQuery({
    queryKey: [...GK, 'watch-groups', group.id, 'members'],
    queryFn: ({ signal }) => api.get(`v1/guard/watch-groups/${group.id}/members`, watchMembersResponse, { signal }),
  })
  const [picked, setPicked] = useState<Set<string>>(new Set())
  const [reason, setReason] = useState('')
  const done = (text: string) => {
    intent.reset()
    toast(text)
    setPicked(new Set())
    void invalidate('watch-groups')
  }
  const release = useMutation({
    mutationFn: () => {
      const body = { subscription_ids: [...picked], reason: reason.trim() }
      return api.post('v1/guard/watch-members/release', watchReleaseResponse, { body, idempotencyKey: intent.keyFor(['release', body]) })
    },
    onSuccess: (r) => done(`已放回 ${r.released} 份，下次拉取拿回真地址`),
    onError: (e) => fail(e, { intent }),
  })
  const promote = useMutation({
    mutationFn: () => {
      const body = { subscription_ids: [...picked], reason: reason.trim() }
      return api.post('v1/guard/watch-members/promote', watchPromoteResponse, { body, idempotencyKey: intent.keyFor(['promote', body]) })
    },
    onSuccess: (r) => done(`已升内鬼组 ${r.accounts} 个账号，移出观察组 ${r.released} 份`),
    onError: (e) => fail(e, { intent }),
  })
  const members = list.data?.members ?? []
  const all = members.length > 0 && picked.size === members.length
  const toggle = (id: string) => setPicked((s) => { const n = new Set(s); if (n.has(id)) n.delete(id); else n.add(id); return n })
  const cols: TableColumn<WatchMember>[] = [
    { key: 'pick', header: <Checkbox aria-label="全选" checked={all} indeterminate={picked.size > 0 && !all} onChange={() => setPicked(all ? new Set() : new Set(members.map((m) => m.subscription_id)))} />, width: '44px', render: (m) => <Checkbox aria-label={`选中订阅 ${m.uid}`} checked={picked.has(m.subscription_id)} onChange={() => toggle(m.subscription_id)} /> },
    { key: 'uid', header: '订阅号', width: '90px', render: (m) => <span className={css.mono}>{m.uid}</span> },
    { key: 'email', header: '账号', render: (m) => <span className={css.ellipsis}>{m.email || '—'} {m.reseller && <Tag tone="warn">分销</Tag>}</span> },
    { key: 'at', header: '入组时间', width: '168px', hideOnMobile: true, render: (m) => <span className={css.time}>{formatDateTime(m.joined_at)}</span> },
  ]
  const busy = release.isPending || promote.isPending
  return (
    <Modal
      open
      onClose={onClose}
      title={`${group.name} 的成员`}
      size="lg"
      tall
      divided
      footerStart={
        <Button size="dialog" variant="danger" disabled={picked.size === 0 || busy} busy={promote.isPending} onClick={() => promote.mutate()}>
          升内鬼组（{picked.size}）
        </Button>
      }
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={busy}>
            关闭
          </Button>
          <Button size="dialog" variant="primary" disabled={picked.size === 0 || busy} busy={release.isPending} onClick={() => release.mutate()}>
            放回（{picked.size}）
          </Button>
        </>
      }
    >
      <div className={css.form}>
        <Input label="原因（选填，写进审计）" value={reason} onChange={(e) => setReason(e.target.value)} />
        <p className={css.faint}>放回＝确认正常，移出观察组。升内鬼组按账号：他全部订阅换成假线路并换节点身份；分销订阅不能整号升。</p>
        <Card flush>
          <QueryView query={list} rows={4} isEmpty={(d) => d.members.length === 0} empty={<p className={css.reasonRow}><span className={css.muted}>这组没有订阅。</span></p>}>
            {(d) => <Table<WatchMember> label="观察组成员" columns={cols} rows={d.members} rowKey={(m) => m.subscription_id} footer={<span className={css.footText}>共 {d.members.length} 份</span>} />}
          </QueryView>
        </Card>
      </div>
    </Modal>
  )
}

function CloseModal({ group, onClose }: { group: WatchGroup; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const intent = useIntentKey()
  const save = useMutation({
    mutationFn: () => api.post(`v1/guard/watch-groups/${group.id}/close`, noContent, { idempotencyKey: intent.keyFor(['close', group.id]) }),
    onSuccess: () => {
      intent.reset()
      toast('已关闭')
      void invalidate('watch-groups')
      onClose()
    },
    onError: (e) => fail(e, { intent }),
  })
  return (
    <Modal open onClose={onClose} title={`关闭 ${group.name}？`} size={440} actions={<DialogActions onClose={onClose} busy={save.isPending} label="关闭这组" danger onSubmit={() => save.mutate()} />}>
      <p>{group.members > 0 ? `这组还有 ${group.members} 份订阅，先放回或升内鬼组再关。` : '关闭后诱饵配置一并删除，组和成员记录保留。'}</p>
    </Modal>
  )
}
