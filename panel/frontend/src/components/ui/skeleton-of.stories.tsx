import type { Meta, StoryObj } from '@storybook/react-vite'
import { rectsOf } from 'skullet/internal'
import { expect, waitFor } from 'storybook/test'
import { Input, Switch } from '../../ui'
import { Button } from './button'
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from './card'
import { SettingLine, SettingLines } from './setting-line'
import { SkeletonOf } from './skeleton-of'

/** 一张选购卡。占位用的那份只换样例文字，结构和加载完的这份是同一个组件 */
function PlanCard({ name, note, traffic, price }: { name: string; note: string; traffic: string; price: string }) {
  return (
    <Card className="w-64">
      <CardHeader>
        <CardTitle>{name}</CardTitle>
        <CardDescription>{note}</CardDescription>
      </CardHeader>
      <CardContent className="text-body tabular-nums">{traffic}</CardContent>
      <CardFooter className="justify-between gap-3">
        <span className="text-body tabular-nums">{price}</span>
        <Button>立即购买</Button>
      </CardFooter>
    </Card>
  )
}

const SAMPLE_CARDS = (
  <div className="flex flex-wrap gap-4">
    <PlanCard name="套餐名称" note="一句话的套餐说明" traffic="每月 100 GB" price="¥00.00 / 月" />
    <PlanCard name="另一个套餐" note="一句话的套餐说明" traffic="每月 100 GB" price="¥00.00 / 月" />
  </div>
)

const meta = {
  title: '新组件/SkeletonOf 量出来的占位',
  component: SkeletonOf,
  args: { label: '套餐加载中', children: SAMPLE_CARDS },
  decorators: [
    (Story) => (
      <div data-slot="skeleton-of-demo">
        <Story />
      </div>
    ),
  ],
} satisfies Meta<typeof SkeletonOf>

export default meta
type Story = StoryObj<typeof meta>

/** 灰条盖在每行字和每个按钮的位置上，由组件量出来 */
const bars = (canvasElement: HTMLElement) => {
  const layer = canvasElement.querySelector('[skullet-layer]')
  return layer ? rectsOf(layer) : []
}

/** 卡片的框照原样留着，字按行画条，按钮画成一整块 */
export const 默认: Story = {
  play: async ({ canvasElement }) => {
    // 首帧就应有每张卡的四行字和一个按钮，不能等计时器再补画。
    await expect(bars(canvasElement)).toHaveLength(10)
    const button = canvasElement.querySelector('button')!
    await expect(button).not.toBeVisible()
    // 宽度等网页字体到齐、组件重量之后再比：Playwright 1.66 的 Chromium 里 play 开始时字体常常还在加载，
    // 那一刻按钮与灰条量的是两种字体下的宽度（81 对 86）；字体换上后按钮变窄，skullet 在下一帧重量灰条，两边都是 72。
    // 重量的时机由 skullet 自己排，慢机器上两帧不够，所以反复核对同一条断言直到成立（waitFor 缺省 1 秒），容差不放宽。
    await waitFor(() => expect(bars(canvasElement).some((bar) => Math.abs(bar.offsetWidth - button.offsetWidth) <= 1)).toBe(true))
    const status = canvasElement.querySelector('[data-slot="skeleton-of"]')!
    await expect(status).toHaveAttribute('aria-busy', 'true')
    await expect(status).toHaveAccessibleName('套餐加载中')
  },
}

/** 上面是占位、下面是加载完的内容：两份一样高，数据回来时页面不跳 */
export const 和内容对照: Story = {
  render: (args) => (
    <div className="flex flex-col gap-6">
      <SkeletonOf {...args} />
      <div className="flex flex-wrap gap-4">
        <PlanCard name="轻量套餐" note="适合一个人日常用" traffic="每月 100 GB" price="¥15.00 / 月" />
        <PlanCard name="家庭套餐" note="全家五台设备一起用" traffic="每月 500 GB" price="¥45.00 / 月" />
      </div>
    </div>
  ),
}

/** 列表行：每行两条字，长短跟着样例文字走 */
export const 列表行: Story = {
  args: {
    label: '设备加载中',
    children: (
      <ul className="max-w-md divide-y divide-border rounded-xl border border-border bg-card">
        {['这台设备的名字', '另一台设备', '第三台设备'].map((name) => (
          <li key={name} className="flex flex-col gap-0.5 px-4 py-3">
            <span className="text-body">{name}</span>
            <span className="text-label text-muted-foreground">刚刚活跃</span>
          </li>
        ))}
      </ul>
    ),
  },
}

/** 表单：输入框、开关这类控件各画成一整块，圆角跟着控件 */
export const 表单: Story = {
  args: {
    label: '设置加载中',
    children: (
      <SettingLines>
        <SettingLine label="站点名">
          <Input aria-label="站点名" defaultValue="" />
        </SettingLine>
        <SettingLine label="客服邮箱" hint="显示在用户端页脚">
          <Input aria-label="客服邮箱" defaultValue="" />
        </SettingLine>
        <SettingLine toggle label="允许搜索引擎收录首页">
          <Switch aria-label="允许搜索引擎收录首页" />
        </SettingLine>
      </SettingLines>
    ),
  },
}

/** 一段正文折成几行就画几条，每条的宽度是那一行字的宽度 */
export const 多行文字: Story = {
  args: {
    label: '文章加载中',
    children: (
      <article className="max-w-md">
        <h3 className="text-heading">文章的标题</h3>
        <p className="mt-2 text-body">
          文章的第一段正文，用来撑出几行的宽度：加载完的内容大致也是这么长，占位的行数和每行的宽度就都对得上，最后一行短一些。
        </p>
      </article>
    ),
  },
}

/** label 不传时读屏读「加载中」 */
export const 缺省读屏文案: Story = {
  args: { label: undefined },
  play: async ({ canvasElement }) => {
    await expect(canvasElement.querySelector('[data-slot="skeleton-of"]')!).toHaveAccessibleName('加载中')
  },
}
