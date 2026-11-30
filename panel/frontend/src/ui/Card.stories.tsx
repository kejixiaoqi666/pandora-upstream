import type { Meta, StoryObj } from '@storybook/react-vite'
import { Button } from './Button'
import { Card } from './Card'
import { Tag } from './Tag'

const meta = {
  title: '基础组件/Card 卡片',
  component: Card,
  args: { title: '节点池', children: '香港 · 4 个节点 · 绑定 标准版、专业版' },
  decorators: [(Story) => <div style={{ maxWidth: 480 }}><Story /></div>],
} satisfies Meta<typeof Card>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 带操作: Story = { args: { extra: <Button size="xs">编辑</Button>, subtitle: '上次修改 3 分钟前' } }
export const 浅底: Story = { args: { tint: true, title: '标准版', extra: <Tag tone="ok">38 天后到期</Tag> } }
export const 底栏: Story = {
  args: {
    footer: (
      <>
        <span>改动会在节点下次拉取时生效</span>
        <Button size="sm" variant="primary">保存</Button>
      </>
    ),
  },
}
export const 无标题: Story = { args: { title: undefined } }
export const 超长标题: Story = { args: { title: '这是一个特别长的卡片标题，用来看换行和截断在窄宽度下的表现', extra: <Button size="xs">编辑</Button> } }
