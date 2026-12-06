import { useState } from 'react'
import { Fold } from '../../kit'
import { SiteCard } from './SiteCard'
import { DownloadsCard } from './DownloadsCard'
import { DomainsCard } from './DomainsCard'
import { HomeCard } from './HomeCard'
import css from './theme.module.css'

/** 「站点设置」页签：站点名、时区、域名分工在外面；搜索收录、用户端首页与客户端下载配好一次很少再动，收进折叠组 */
export function SiteTab() {
  const [open, setOpen] = useState(false)
  return (
    <div className={css.stack}>
      <SiteCard />

      <DomainsCard />

      <Fold title="用户端首页与客户端下载" hint="配好一次基本不再动，需要时点开" open={open} onToggle={setOpen}>
        <HomeCard />
        <DownloadsCard />
      </Fold>
    </div>
  )
}
