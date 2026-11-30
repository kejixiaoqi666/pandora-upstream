import { Add01Icon, ArrowDown01Icon, ArrowUp01Icon, Delete02Icon } from '@hugeicons-pro/core-stroke-rounded'
import { useMutation, useQuery } from '@tanstack/react-query'
import { useRef, useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, Card, IconButton, Input, QueryView, Select, Skeleton, useToast } from '../../../ui'
import {
  DOWNLOAD_NAME_HINT,
  DOWNLOAD_PLATFORMS,
  DOWNLOADS_MAX,
  downloadsChange,
  validateDownloads,
  type DownloadDraft,
} from './downloadsForm'
import { moveFaq } from './homeForm'
import { useFailure, useInvalidateContent } from './queries'
import { downloadsSettingsSchema, type DownloadsSettings } from './schemas'
import css from './downloads.module.css'

function useDownloadsSettings() {
  const api = useApi()
  return useQuery({
    queryKey: ['admin', 'content', 'downloads'],
    queryFn: ({ signal }) => api.get('v1/settings/downloads', downloadsSettingsSchema, { signal }),
  })
}

/** 已保存的行按下标给 key：第一次改动时生成草稿，key 与渲染时一致，输入框不会因此重挂、丢焦点 */
function draftFromCurrent(apps: DownloadsSettings['apps']): DownloadDraft[] {
  return apps.map((a, i) => ({ key: `dl-saved-${i}`, ...a }))
}

function clearAppErrors(prev: Record<string, string>): Record<string, string> {
  const next = { ...prev }
  for (const k of Object.keys(next)) {
    if (k === 'apps' || k.startsWith('apps.')) delete next[k]
  }
  return next
}

export function DownloadsCard() {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateContent()
  const settings = useDownloadsSettings()
  const keyRef = useRef({ n: 0 })

  const [draft, setDraft] = useState<DownloadDraft[] | null>(null)
  const [errors, setErrors] = useState<Record<string, string>>({})

  const current = settings.data
  const list: DownloadDraft[] = draft ?? draftFromCurrent(current?.apps ?? [])
  const change = current ? downloadsChange(current, draft) : null

  const save = useMutation({
    mutationFn: (b: DownloadsSettings) => api.post('v1/settings/downloads', downloadsSettingsSchema, { body: b }),
    onSuccess: () => {
      toast('下载地址已保存')
      setDraft(null)
      setErrors({})
      void invalidate('downloads')
    },
    onError: (error) => fail(error, { fields: setErrors }),
  })

  const ensureDraft = (): DownloadDraft[] => {
    if (draft !== null) return draft
    const next = draftFromCurrent(current?.apps ?? [])
    setDraft(next)
    return next
  }

  const edit = (i: number, patch: Partial<DownloadDraft>) => {
    setDraft(ensureDraft().map((row, j) => (j === i ? { ...row, ...patch } : row)))
    const field = Object.keys(patch)[0] as 'platform' | 'name' | 'url'
    const key = `apps.${i}.${field}`
    if (errors[key]) setErrors((prev) => ({ ...prev, [key]: '' }))
  }

  const submit = () => {
    if (!change) return
    const errs = validateDownloads(change.apps)
    if (Object.keys(errs).length > 0) {
      setErrors(errs)
      return
    }
    save.mutate(change)
  }

  const pending = save.isPending

  return (
    <Card title="客户端下载" subtitle="用户端「添加到 App」里按系统给的官方下载入口；只收 https 网页地址，一条都不填就不显示下载入口">
      {settings.isPending && <Skeleton height={32} />}
      {settings.isError && (
        <QueryView query={settings} empty={null}>
          {() => null}
        </QueryView>
      )}
      {current && (
        <div className={css.body}>
          <div className={css.head}>
            <span className={css.count}>
              {list.length} / {DOWNLOADS_MAX}
            </span>
          </div>
          {list.length === 0 ? (
            <p className={css.hint}>还没有下载地址。{DOWNLOAD_NAME_HINT}。</p>
          ) : (
            <ol className={css.list}>
              {list.map((item, i) => (
                <li key={item.key} className={css.item}>
                  <div className={css.fields}>
                    <Select
                      label={`系统 ${i + 1}`}
                      placeholder="选系统"
                      options={DOWNLOAD_PLATFORMS}
                      value={item.platform}
                      error={errors[`apps.${i}.platform`]}
                      disabled={pending}
                      onChange={(e) => edit(i, { platform: e.target.value })}
                    />
                    <Input
                      label={`App 名称 ${i + 1}`}
                      maxLength={40}
                      value={item.name}
                      error={errors[`apps.${i}.name`]}
                      disabled={pending}
                      onChange={(e) => edit(i, { name: e.target.value })}
                    />
                    <Input
                      label={`下载地址 ${i + 1}`}
                      placeholder="https://"
                      inputMode="url"
                      maxLength={500}
                      mono
                      value={item.url}
                      error={errors[`apps.${i}.url`]}
                      disabled={pending}
                      onChange={(e) => edit(i, { url: e.target.value })}
                    />
                  </div>
                  <div className={css.tools}>
                    <IconButton
                      label={`上移第 ${i + 1} 条`}
                      icon={ArrowUp01Icon}
                      size="sm"
                      disabled={pending || i === 0}
                      onClick={() => {
                        setDraft(moveFaq(ensureDraft(), i, -1))
                        setErrors((prev) => clearAppErrors(prev))
                      }}
                    />
                    <IconButton
                      label={`下移第 ${i + 1} 条`}
                      icon={ArrowDown01Icon}
                      size="sm"
                      disabled={pending || i === list.length - 1}
                      onClick={() => {
                        setDraft(moveFaq(ensureDraft(), i, 1))
                        setErrors((prev) => clearAppErrors(prev))
                      }}
                    />
                    <IconButton
                      label={`删除第 ${i + 1} 条`}
                      icon={Delete02Icon}
                      size="sm"
                      disabled={pending}
                      onClick={() => {
                        setDraft(ensureDraft().filter((_, j) => j !== i))
                        setErrors((prev) => clearAppErrors(prev))
                      }}
                    />
                  </div>
                </li>
              ))}
            </ol>
          )}
          {list.length > 0 && <p className={css.hint}>{DOWNLOAD_NAME_HINT}。</p>}
          {errors.apps && (
            <p className={css.error} role="alert">
              {errors.apps}
            </p>
          )}
          <div className={css.actions}>
            <Button
              size="sm"
              variant="secondary"
              icon={Add01Icon}
              disabled={pending || list.length >= DOWNLOADS_MAX}
              onClick={() => {
                setDraft([...ensureDraft(), { key: `dl-new-${keyRef.current.n++}`, platform: '', name: '', url: '' }])
                setErrors((prev) => clearAppErrors(prev))
              }}
            >
              添加一条
            </Button>
            <Button size="sm" disabled={!change} busy={pending} onClick={submit}>
              保存
            </Button>
          </div>
        </div>
      )}
    </Card>
  )
}
