import { useApi } from '../../../shell/runtime'
import { Input, QueryView, Select, Skeleton, Switch, TextArea } from '../../../ui'
import { useAutoSave } from '../../kit'
import type { SiteSettings } from '../../site'
import { timezoneOptions } from './logic'
import { useFailure, useInvalidateContent, useSiteSettings } from './queries'
import { siteSettingsSchema } from './schemas'
import { siteBody, siteFormFrom, type SiteBody } from './siteForm'
import css from './theme.module.css'

/** 站点设置：名称、时区、SEO 都改完即存 */
export function SiteCard() {
  const site = useSiteSettings()
  if (site.isPending) return <Skeleton height={32} />
  if (site.isError)
    return (
      <QueryView query={site} empty={null}>
        {() => null}
      </QueryView>
    )
  return <SiteForm saved={site.data} />
}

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

  return (
    <>
      <div className={css.siteRow}>
        <Input label="站点名" maxLength={40} {...auto.text('name')} />
        <Select label="时区" options={timezoneOptions(saved.timezone)} {...auto.pick('timezone')} />
      </div>
      <p className={css.hint}>
        站点名用在浏览器标题、邮件和订阅配置名里；用户端用量图按天统计、后台收入趋势都按这个时区切日；修改只影响之后的数据，已记下的按日用量不重算。
      </p>
      <div className={css.siteSeo}>
        <Input
          label="搜索关键词"
          hint="用英文逗号分隔，写进用户端首页的 keywords；留空不写。最多 200 字"
          maxLength={200}
          {...auto.text('seo_keywords')}
        />
        <TextArea
          label="站点描述"
          hint="搜索结果与分享卡片里的简介；留空时用主题标语。最多 160 字"
          rows={2}
          maxLength={160}
          {...auto.text('seo_description')}
        />
        <Switch
          label={indexingStatus ? `允许搜索引擎收录用户端首页 · ${indexingStatus}` : '允许搜索引擎收录用户端首页'}
          {...auto.toggle('allow_indexing')}
        />
        <p className={css.hint}>
          关着时用户端首页带 noindex、robots.txt 整站不许抓；开了也只放行首页，登录后的页面、后台与订阅链接始终不收录。
        </p>
      </div>
    </>
  )
}
