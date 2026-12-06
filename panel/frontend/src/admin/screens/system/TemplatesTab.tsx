import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, ConfirmModal, Empty, FilterTabs, Input, Modal, QueryView, Table, Tag, TextArea, useToast } from '../../../ui'
import { CHANNEL_LABEL, insertVariable, templateKey, templateMeta, templateName, validateTemplate, type Draft } from './logic'
import { SK, useFailure, useTemplates } from './queries'
import { CHANNELS, templatePreview, templateReset, templateSaved, templateTested, type Channel, type Template, type TemplateRow } from './schemas'
import css from './templates.module.css'
import sysCss from './system.module.css'

interface TableItem {
  template: Template
  name: string
  code: string
  status: { label: string; tone: 'ok' | 'warn' | 'muted' }
}

export function TemplatesTab() {
  const templates = useTemplates()
  const [channel, setChannel] = useState<Channel>('email')
  const [selected, setSelected] = useState<string | null>(null)
  const [drafts, setDrafts] = useState<Record<string, Draft>>({})

  return (
    <QueryView query={templates} rows={6} empty={<Empty bare title="没有通知模板" description="模板由系统迁移写入，升级后会出现在这里。" />}>
      {(list) => {
        const inChannel = list.filter((t) => t.channel === channel)
        const current = inChannel.find((t) => templateKey(t) === selected) ?? null
        const rows: TableItem[] = inChannel.map((t) => ({
          template: t,
          name: templateName(t.code),
          code: t.code,
          status: templateMeta(t, drafts[templateKey(t)]),
        }))
        return (
          <div className={sysCss.stack}>
            <FilterTabs
              label="渠道"
              value={channel}
              onChange={setChannel}
              items={CHANNELS.map((c) => ({ value: c, label: CHANNEL_LABEL[c] }))}
            />
            <Table
              boxed
              label="通知模板"
              rows={rows}
              rowKey={(r) => templateKey(r.template)}
              onRowClick={(r) => setSelected(templateKey(r.template))}
              empty={<Empty bare title="这个渠道目前没有可编辑的模板。" />}
              columns={[
                { key: 'name', header: '模板', render: (r) => <span className={css.name}>{r.name}</span> },
                { key: 'code', header: '标识', hideOnMobile: true, render: (r) => <span className={css.code}>{r.code}</span> },
                {
                  key: 'status',
                  header: '状态',
                  width: '112px',
                  align: 'right',
                  render: (r) => {
                    if (r.status.label === '已自定义') {
                      return <Tag tone="neutral">已自定义</Tag>
                    }
                    if (r.status.tone === 'warn') {
                      return <span className={css.statusWarn}>{r.status.label}</span>
                    }
                    return <span className={css.statusDefault}>{r.status.label}</span>
                  },
                },
              ]}
            />
            {current && (
              <TemplateEditor
                key={templateKey(current)}
                template={current}
                draft={drafts[templateKey(current)]}
                onDraft={(d) => setDrafts((all) => {
                  const next = { ...all }
                  if (d) next[templateKey(current)] = d
                  else delete next[templateKey(current)]
                  return next
                })}
                onClose={() => setSelected(null)}
              />
            )}
          </div>
        )
      }}
    </QueryView>
  )
}

/** 值稳定 delay 毫秒后才更新，给预览请求防抖 */
function useDebounced<T>(value: T, delay: number): T {
  const [out, setOut] = useState(value)
  useEffect(() => {
    const timer = setTimeout(() => setOut(value), delay)
    return () => clearTimeout(timer)
  }, [value, delay])
  return out
}

function TemplateEditor({ template: t, draft, onDraft, onClose }: { template: Template; draft: Draft | undefined; onDraft: (d: Draft | null) => void; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const client = useQueryClient()
  const body = useRef<HTMLTextAreaElement>(null)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [resetting, setResetting] = useState(false)
  const [to, setTo] = useState('')
  const value: Draft = draft ?? { subject: t.subject, body: t.body }
  const dirty = value.subject !== t.subject || value.body !== t.body
  const meta = templateMeta(t, draft)
  const edit = (patch: Partial<Draft>) => {
    setErrors({})
    const next = { ...value, ...patch }
    onDraft(next.subject === t.subject && next.body === t.body ? null : next)
  }

  // ---- 预览：没改用列表带回的，改了防抖后请后端渲染 ----
  // 只防抖字符串：对象每次渲染都是新的，拿它当依赖会 300ms 一轮地自己重渲染
  const subject = useDebounced(value.subject, 300)
  const text = useDebounced(value.body, 300)
  const preview = useQuery({
    queryKey: [...SK, 'preview', t.code, t.channel, subject, text],
    queryFn: ({ signal }) => api.post('v1/mail/templates/preview', templatePreview, { signal, body: { code: t.code, channel: t.channel, subject, body: text } }),
    enabled: dirty,
    placeholderData: (prev) => prev,
    staleTime: Infinity,
  })
  const shown = dirty && preview.data ? preview.data : { preview_subject: t.preview_subject, preview_body: t.preview_body, unknown_variables: [] }

  /** 保存 / 恢复后把新行写回列表缓存（响应不含 has_default / description，沿用原值），再重拉一次 */
  const writeBack = (row: TemplateRow, rendered?: { preview_subject: string; preview_body: string }) => {
    client.setQueryData<Template[]>([...SK, 'templates'], (list) => list?.map((x) => (templateKey(x) === templateKey(row) ? { ...x, ...row, ...rendered } : x)))
    onDraft(null)
    void client.invalidateQueries({ queryKey: [...SK, 'templates'] })
  }

  const save = useMutation({
    mutationFn: (d: Draft) => api.post('v1/mail/templates', templateSaved, { body: { code: t.code, channel: t.channel, subject: d.subject, body: d.body } }),
    onSuccess: (r) => {
      toast('模板已保存')
      writeBack(r.template, { preview_subject: r.preview_subject, preview_body: r.preview_body })
    },
    onError: (e) => fail(e, (f) => setErrors(f)),
  })
  const reset = useMutation({
    mutationFn: () => api.post('v1/mail/templates/reset', templateReset, { body: { code: t.code, channel: t.channel } }),
    onSuccess: (r) => {
      toast('已恢复默认')
      setErrors({})
      // 恢复的响应不带渲染结果，预览等列表重拉
      writeBack(r.template)
    },
    onError: (e) => fail(e),
  })
  const test = useMutation({
    mutationFn: (address: string) => api.post('v1/mail/templates/test', templateTested, { body: { code: t.code, channel: t.channel, to: address, ...(dirty ? { subject: value.subject, body: value.body } : {}) } }),
    onSuccess: () => toast(`测试信已发送至 ${to.trim()}`),
    onError: (e) => fail(e, (f) => setErrors(f)),
  })

  const submit = () => {
    const errs = validateTemplate(value)
    setErrors(errs)
    if (Object.keys(errs).length === 0) save.mutate(value)
  }

  const insert = (name: string) => {
    const el = body.current
    const next = insertVariable(value.body, el?.selectionStart ?? value.body.length, el?.selectionEnd ?? value.body.length, name)
    edit({ body: next.text })
    requestAnimationFrame(() => {
      el?.focus()
      el?.setSelectionRange(next.cursor, next.cursor)
    })
  }

  // 底部灰字：没自定义且没改 = 已是默认；没有内置默认内容的模板写明；其余提示保存即生效
  const footerHint = !t.has_default ? '这个模板没有内置默认内容' : t.is_default && !dirty ? '已经是默认内容' : '保存后新通知立即使用这份内容'
  const canReset = t.has_default && (dirty || !t.is_default)
  const busy = save.isPending || reset.isPending
  return (
    <Modal
      open
      onClose={onClose}
      size={720}
      title={templateName(t.code)}
      subtitle={
        <>
          {t.code} · {CHANNEL_LABEL[t.channel]}
          {t.description ? ` · ${t.description}` : ''}
        </>
      }
      headExtra={<span className={`${sysCss[meta.tone]} ${sysCss.faint}`}>{meta.label}</span>}
      divided
      footerStart={<span className={sysCss.faint}>{footerHint}</span>}
      actions={
        <>
          <Button size="dialog" disabled={busy || !canReset} title={t.has_default ? undefined : '这个模板没有内置默认内容'} busy={reset.isPending} onClick={() => setResetting(true)}>
            恢复默认
          </Button>
          <Button size="dialog" variant="primary" disabled={!dirty} busy={save.isPending} onClick={submit}>
            保存
          </Button>
        </>
      }
    >
      <div className={css.body}>
        <Input label="主题" value={value.subject} error={errors.subject} disabled={busy} onChange={(e) => edit({ subject: e.target.value })} />
        <TextArea ref={body} label="正文" mono rows={10} value={value.body} error={errors.body} disabled={busy} onChange={(e) => edit({ body: e.target.value })} />
        {t.allowed_variables.length > 0 && (
          <div className={sysCss.row} aria-label="插入变量">
            <span className={sysCss.faint}>插入变量</span>
            {t.allowed_variables.map((v) => (
              <button key={v} type="button" className={sysCss.chip} onClick={() => insert(v)}>
                {`{{${v}}}`}
              </button>
            ))}
          </div>
        )}
        {shown.unknown_variables.length > 0 && !errors.body && (
          <div className={sysCss.error} role="alert">
            用到了这个模板不提供的变量：{shown.unknown_variables.join('、')}，保存会被拒绝。可用变量：{t.allowed_variables.join('、') || '无'}
          </div>
        )}
        <div className={css.previewHead}>
          <span className={css.previewTitle}>预览</span>
          <span className={sysCss.faint}>
            以示例数据预览{dirty && preview.isFetching ? ' · 渲染中…' : ''}
          </span>
        </div>
        <div className={css.previewBody}>
          <div className={css.previewSubject}>{shown.preview_subject}</div>
          <div className={css.previewText}>{shown.preview_body}</div>
        </div>
        {t.channel === 'email' && (
          <div className={sysCss.row}>
            <Input size="sm" type="email" aria-label="测试收件地址" fieldClassName={sysCss.grow} placeholder="收件地址" value={to} error={errors.to} onChange={(e) => setTo(e.target.value)} />
            <Button size="sm" disabled={!to.trim()} busy={test.isPending} title={dirty ? '发送的是当前未保存的草稿' : undefined} onClick={() => test.mutate(to.trim())}>
              实发测试信
            </Button>
          </div>
        )}
      </div>

      <ConfirmModal
        open={resetting}
        title={`恢复「${templateName(t.code)}」的默认内容？`}
        body="自定义的主题与正文会被内置默认内容覆盖，不能撤销；未保存的修改也会一并丢弃。"
        confirmLabel="恢复默认"
        tone="danger"
        onConfirm={() => {
          reset.mutate()
          setResetting(false)
        }}
        onCancel={() => setResetting(false)}
      />
    </Modal>
  )
}
