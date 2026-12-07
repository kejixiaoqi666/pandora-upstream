import { useApi } from '../../../shell/runtime'
import { useState } from 'react'
import { Card, Input, QueryView, Select, Skeleton, Switch, TextArea } from '../../../ui'
import { Fold, useAutoSave } from '../../kit'
import type { SiteSettings } from '../../site'
import { timezoneOptions } from './logic'
import { useFailure, useInvalidateContent, useSiteSettings } from './queries'
import { siteSettingsSchema } from './schemas'
import { seoConfigured, siteBody, siteFormFrom, type SiteBody } from './site-form'
import css from './theme.module.css'

/** 站点设置：名称、时区，下面接搜索收录（SEO，配一次基本不动）的折叠组，同属站点一组、组内间距。都改完即存 */
export function SiteCard() {
  const site = useSiteSettings()
  if (site.isPending)
    return (
      <Card title="站点设置">
        <Skeleton height={32} />
      </Card>
    )
  if (site.isError)
    return (
      <Card title="站点设置">
        <QueryView query={site} empty={null}>
          {() => null}
        </QueryView>
      </Card>
    )
  return <SiteForm saved={site.data} />
}

const SEO_KEYS = ['seo_keywords', 'seo_description', 'allow_indexing'] as const

function SiteForm({ saved }: { saved: SiteSettings }) {
  const api = useApi()
  const fail = useFailure()
  const invalidate = useInvalidateContent()
  const savedForm = siteFormFrom(saved)
  const auto = useAutoSave({
    saved: () => savedForm,
    build: siteBody,
    send: async (body: SiteBody) => {
      await api.post('v1/settings/site', siteSettingsSchema, { body })
      await invalidate('site')
    },
    fail,
  })
  const indexingStatus = auto.statusOf('allow_indexing')
  // 有已配置的内容时首次进来就展开；有校验错误时强制展开、不让合上
  const [seoOpen, setSeoOpen] = useState(() => seoConfigured(savedForm))
  const seoError = SEO_KEYS.some((k) => auto.errors[k])

  return (
    <Card data-focus="site" title="站点设置">
      <div className={css.siteGroup}>
        <div className={css.siteRow}>
          <Input label="站点名" maxLength={40} {...auto.text('name')} />
          <Select label="时区" hint="只影响之后的数据" options={timezoneOptions(saved.timezone)} {...auto.pick('timezone')} />
        </div>
        <Fold title="搜索收录" hint="关键词、描述、是否收录" open={seoOpen || seoError} onToggle={(next) => !seoError && setSeoOpen(next)}>
          <div className={css.siteSeo}>
            <Input label="搜索关键词" placeholder="用英文逗号分隔" maxLength={200} {...auto.text('seo_keywords')} />
            <TextArea label="站点描述" hint="搜索结果里的简介" rows={2} maxLength={160} {...auto.text('seo_description')} />
            <Switch
              label={indexingStatus ? `允许搜索引擎收录用户端首页 · ${indexingStatus}` : '允许搜索引擎收录用户端首页'}
              {...auto.toggle('allow_indexing')}
            />
          </div>
        </Fold>
      </div>
    </Card>
  )
}
