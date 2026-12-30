import { SkeletonOf } from '@/components/ui/skeleton-of'
import { Btn, Eyebrow, Hero, Meta, Row, Rows, SectionTitle } from '../../kit'
import css from './Copy.module.css'
import { TrafficMeter } from './Meter'
import week from './UsageWeek.module.css'

const GIB = 1024 ** 3
const SAMPLE = { plan_kind: 'subscription', traffic_limit: 200 * GIB, traffic_used: 100 * GIB, bonus_bytes: 0 } as const
/** 两个页签：多份最少两份，手机上也排得下一行 */
const SAMPLE_TABS = ['专业版 ····0000', '标准版 ····0000'] as const

function WeekSample() {
  return (
    <div className={week.week}>
      <div className={week.head}>
        <div>
          <span className={week.k}>最近 7 天</span>
          <b className={week.total}>00G</b>
        </div>
      </div>
      <svg className={week.ghost} />
    </div>
  )
}

/** 照 Copies 与 Copy 排版，不提前画出告警底色和进度条填充。 */
export function SubsSkeleton({ multi }: { multi: boolean }) {
  return (
    <SkeletonOf label="套餐加载中" className="[&_i]:invisible">
      {/* 页签与卡片在页面里是 .page 的两个子元素，中间隔 .page 的 gap */}
      <div className="flex flex-col gap-(--space-16)">
        {/* 页签：与 Copies 同样的外边距与内边距；用 div 让名字和剩余各画一条，不画成一整块 */}
        {multi && (
          <div className="-mx-3 -mt-2 mb-5 flex flex-wrap gap-y-1">
            {SAMPLE_TABS.map((name) => (
              <div key={name} className="flex max-w-full flex-none flex-col gap-1 rounded-lg px-3 pt-2 pb-2.5 text-label whitespace-nowrap">
                <b className="font-semibold">{name}</b> <small className="text-label">剩 000G · 00 天</small>
              </div>
            ))}
          </div>
        )}
        <div className={css.copy}>
          <Hero pill="还剩 30 天">
            <Eyebrow className={css.eyebrow}>站点名 · 按时间</Eyebrow>
            <div className={css.titleRow}>
              <h2 className={css.title}>套餐名称</h2>
            </div>
            <TrafficMeter sub={SAMPLE} />
            <Meta size="sm" className={css.metaLine}>
              2026年1月1日 00:00 到期 · 1 / 3 台设备在线
            </Meta>
            <div className={css.heroFoot}>
              <Btn tone="hot" grow>
                添加到 App
              </Btn>
              <Btn tone="soft">续费 · 到 2026年1月1日</Btn>
            </div>
          </Hero>
          <SectionTitle as="h3">流量</SectionTitle>
          <Rows>
            <WeekSample />
            <Row icon="plus" title="流量加油包" sub="只在本期有效" value="¥00 起" valueTone="num" />
          </Rows>
          <SectionTitle as="h3">这一份</SectionTitle>
          <Rows>
            <Row icon="link" title="链接" sub="····0000 · App 里显示为 套餐名称" />
            <Row icon="chart" title="节点和每天用量" />
            <Row icon="swap" title="换个套餐" />
            <Row icon="edit" title="起名字" />
          </Rows>
        </div>
      </div>
    </SkeletonOf>
  )
}

/** 「流量不够」页的加载占位 */
export function MeterSkeleton() {
  return (
    <SkeletonOf label="流量加载中" className="[&_i]:invisible">
      <Hero>
        <div className="-mt-6">
          <TrafficMeter sub={SAMPLE} />
        </div>
      </Hero>
    </SkeletonOf>
  )
}
