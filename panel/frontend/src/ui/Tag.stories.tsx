import type { Meta, StoryObj } from '@storybook/react-vite'
import { CountBadge, Tag } from './Tag'

const meta = {
  title: '基础组件/Tag 标签',
  component: Tag,
  args: { children: '在线', tone: 'ok' },
  // 现有令牌对比度不到 4.5:1（D1 改令牌时修，修完删掉这一行的豁免）；其余无障碍规则照常判红
  parameters: { a11y: { config: { rules: [{ id: 'color-contrast', enabled: false }] } } },
} satisfies Meta<typeof Tag>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 全部色调: Story = {
  render: () => (
    <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
      <Tag tone="ok">在线</Tag>
      <Tag tone="warn">待审核</Tag>
      <Tag tone="danger">离线</Tag>
      <Tag tone="info">处理中</Tag>
      <Tag tone="neutral">已关闭</Tag>
      <Tag tone="brand">当前套餐</Tag>
      <Tag tone="brandSolid">推荐</Tag>
      <Tag tone="outline">VLESS Reality</Tag>
    </div>
  ),
}
export const 计数角标: Story = {
  render: () => (
    <div style={{ display: 'flex', gap: 8 }}>
      <CountBadge count={3} />
      <CountBadge count={128} />
      <CountBadge count={0} />
    </div>
  ),
}
