import { Add01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { useMutation } from '@tanstack/react-query'
import { useId, useState } from 'react'
import { Row, RowList } from '../../kit'
import { useApi } from '../../../shell/runtime'
import { Button, Card, ConfirmModal, Empty, QueryView, Switch, Tag, TextArea, useToast } from '../../../ui'
import { droppedMessage, slotDirty } from './logic'
import { useFailure, useIntentKey, useInvalidateContent, useSlots, useThemes } from './queries'
import { slotSaved, themeActivated, themeDeleted, type Slot, type Theme } from './schemas'
import { activatedToast, previousActive, themeSkinLabel, themeSwatches, themeTagline, type ThemeTarget } from './theme'
import { ThemeEditor } from './ThemeEditor'
import css from './theme.module.css'

export function ThemeTab() {
  const themes = useThemes()
  const slots = useSlots()
  const [editing, setEditing] = useState<ThemeTarget | null>(null)
  const activate = useActivateTheme()
  const [deleting, setDeleting] = useState<Theme | null>(null)

  return (
    <div className={css.stack}>
      <Card
        flush
        title="主题"
        subtitle="用户端同一时间只用一套，明暗两组随用户切换"
        extra={
          <Button size="sm" icon={Add01Icon} onClick={() => setEditing({ kind: 'create', from: null })}>
            新建
          </Button>
        }
      >
        <QueryView query={themes} rows={2} empty={<Empty bare title="还没有主题" />}>
          {(list) => (
            <RowList label="主题列表">
              {list.map((t) => (
                <ThemeRow
                  key={t.id}
                  theme={t}
                  onCopy={() => setEditing({ kind: 'create', from: t })}
                  onEdit={() => setEditing({ kind: 'edit', theme: t })}
                  onActivate={() => activate(t, previousActive(list, t))}
                  onDelete={() => setDeleting(t)}
                />
              ))}
            </RowList>
          )}
        </QueryView>
      </Card>

      <Card
        flush
        title="前端插槽"
        subtitle="在用户端固定位置插入文本或 HTML；失焦自动保存，脚本、样式与事件属性会被过滤，类名只保留 slot- 开头的，图片只能用站内地址或 data:image"
      >
        <QueryView
          query={slots}
          rows={4}
          empty={<Empty bare title="没有可用的插槽位" description="插槽位由用户端代码定义，升级后会出现在这里。" />}
        >
          {(list) => (
            <div className={css.slots}>
              {list.map((s) => (
                <SlotRow key={s.key} slot={s} />
              ))}
            </div>
          )}
        </QueryView>
      </Card>

      <ThemeEditor target={editing} onClose={() => setEditing(null)} />
      <ThemeDeleteConfirm deleting={deleting} onDone={() => setDeleting(null)} />
    </div>
  )
}

// ---------------------------------------------------------------------------
// 主题列表的一行：色块、名称与标语、激活 / 复制 / 编辑 / 删除
// ---------------------------------------------------------------------------
function ThemeRow({
  theme: t,
  onCopy,
  onEdit,
  onActivate,
  onDelete,
}: {
  theme: Theme
  onCopy: () => void
  onEdit: () => void
  onActivate: () => void
  onDelete: () => void
}) {
  const swatches = themeSwatches(t)
  const tagline = themeTagline(t)
  const meta = [themeSkinLabel(t), tagline ? `标语「${tagline}」` : '没有标语', t.is_active ? '用户端所有用户看到的都是这一套' : ''].filter(Boolean).join(' · ')

  return (
    <Row
      lead={
        <span className={css.sws} aria-hidden="true">
          {swatches.map((c, i) => (
            <span key={i} className={css.swsSwatch} style={{ background: c }} />
          ))}
        </span>
      }
      title={
        <span className={css.themeTitleWrap}>
          <span>{t.name}</span>
          <span className={css.themeCode}>{t.code}</span>
          {t.is_builtin && <Tag tone="neutral">内置</Tag>}
          {t.is_active && <Tag tone="ok">使用中</Tag>}
        </span>
      }
      meta={meta}
      actions={
        <>
          {!t.is_active && (
            <button type="button" className={css.linkBtn} onClick={onActivate}>
              激活
            </button>
          )}
          <button type="button" className={css.linkBtn} onClick={onCopy}>
            复制
          </button>
          {!t.is_builtin && (
            <button type="button" className={`${css.linkBtn} ${css.hideM}`} onClick={onEdit}>
              编辑
            </button>
          )}
          {!t.is_builtin && !t.is_active && (
            <button type="button" className={`${css.linkDanger} ${css.hideM}`} onClick={onDelete}>
              删除
            </button>
          )}
        </>
      }
    />
  )
}

/** 激活：直接生效，toast 带「撤销」换回激活前那一套（第 3 批轻量化，不再确认）；路由上没有幂等中间件，不带键 */
function useActivateTheme() {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateContent()
  const post = (t: Theme) => api.post(`v1/themes/${encodeURIComponent(t.code)}/activate`, themeActivated)
  const run = async (target: Theme, previous: Theme | null, undoing: boolean) => {
    try {
      await post(target)
      if (undoing) toast(`已撤销，换回「${target.name}」`)
      else if (previous) toast(activatedToast(target, previous), 'ok', { action: { label: '撤销', onClick: () => void run(previous, null, true) } })
      else toast(activatedToast(target, null))
    } catch (e) {
      fail(e)
    } finally {
      void invalidate('themes')
    }
  }
  return (target: Theme, previous: Theme | null) => void run(target, previous, false)
}

/** 删除：不能恢复，保留一次确认 */
function ThemeDeleteConfirm({ deleting, onDone }: { deleting: Theme | null; onDone: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateContent()
  const run = async () => {
    try {
      await api.delete(`v1/themes/${encodeURIComponent(deleting!.code)}`, themeDeleted)
      toast(`已删除「${deleting!.name}」`)
    } catch (e) {
      fail(e)
    } finally {
      void invalidate('themes')
      onDone()
    }
  }
  return (
    <ConfirmModal
      open={deleting !== null}
      title={deleting ? `删除「${deleting.name}」？` : ''}
      body="删除后不能恢复。内置主题与正在使用的主题不能删除。"
      confirmLabel="删除主题"
      tone="danger"
      onConfirm={() => void run()}
      onCancel={onDone}
    />
  )
}

// ---------------------------------------------------------------------------
// 插槽：开关切换即保存，文本失焦且真的变了才保存（每次保存都要 reauth 与新幂等键）
// ---------------------------------------------------------------------------
function SlotRow({ slot }: { slot: Slot }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateContent()
  const id = useId()
  // 未改动时为 undefined，显示服务端（净化后）的内容
  const [draft, setDraft] = useState<string | undefined>(undefined)
  const content = draft ?? slot.content

  const save = useMutation({
    mutationFn: (body: { content: string; enabled: boolean }) => api.post(`v1/slots/${encodeURIComponent(slot.key)}`, slotSaved, { body, idempotencyKey: intent.keyFor([slot.key, body]) }),
    onSuccess: (r, body) => {
      intent.reset()
      const dropped = droppedMessage(r.dropped)
      toast(dropped ?? (body.enabled !== slot.enabled ? (body.enabled ? `「${slot.label}」已开启` : `「${slot.label}」已关闭`) : '插槽已保存'), dropped ? 'danger' : 'ok')
      void invalidate('slots').then(() => setDraft(undefined))
    },
    onError: (error) => {
      fail(error, { intent })
    },
  })

  return (
    <div className={css.slot}>
      <div className={css.slotMeta}>
        <label className={css.slotName} htmlFor={`${id}-c`}>
          {slot.label}
        </label>
        <div className={css.slotKey}>{slot.key}</div>
        <Switch
          className={css.slotSwl}
          aria-label={`启用「${slot.label}」`}
          label={slot.enabled ? '已开启' : '已关闭'}
          checked={slot.enabled}
          disabled={save.isPending}
          onChange={(e) => save.mutate({ content, enabled: e.target.checked })}
        />
      </div>
      <TextArea
        id={`${id}-c`}
        className={css.slotArea}
        rows={3}
        mono
        value={content}
        placeholder="留空则不显示"
        disabled={save.isPending}
        onChange={(e) => setDraft(e.target.value)}
        onBlur={() => {
          if (slotDirty(draft, slot)) save.mutate({ content, enabled: slot.enabled })
        }}
      />
    </div>
  )
}
