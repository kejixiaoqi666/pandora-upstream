import type { Meta, StoryObj } from '@storybook/react-vite'
import { Button } from './Button'
import { Empty } from './Empty'

const meta = {
  title: '基础组件/Empty 空状态',
  component: Empty,
  args: { title: '还没有工单', description: '遇到连接或账单问题时，可以在这里联系客服。' },
} satisfies Meta<typeof Empty>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 带下一步: Story = { args: { action: <Button size="sm">新建工单</Button> } }
export const 无外框: Story = { args: { bare: true } }
export const 只有一句: Story = { args: { description: undefined } }
