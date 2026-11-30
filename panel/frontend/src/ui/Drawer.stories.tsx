import type { Meta, StoryObj } from '@storybook/react-vite'
import { fn } from 'storybook/test'
import { Button } from './Button'
import { Card } from './Card'
import { Drawer } from './Drawer'
import { Skeleton } from './Skeleton'
import { Tag } from './Tag'

const meta = {
  title: '基础组件/Drawer 抽屉',
  component: Drawer,
  tags: ['!autodocs'],
  parameters: { layout: 'fullscreen' },
  args: {
    open: true,
    onClose: fn(),
    title: 'PD-2609-3312',
    subtitle: (
      <>
        <Tag tone="ok">已支付</Tag>
        <span>2026-09-23 21:04</span>
      </>
    ),
    actions: (
      <>
        <Button size="dialog">关闭</Button>
        <Button size="dialog" variant="danger">取消订单</Button>
      </>
    ),
    children: <Card title="订单明细">专业版 · 年付 · ¥899.00</Card>,
  },
} satisfies Meta<typeof Drawer>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 加载中: Story = { args: { children: <Skeleton height={160} /> } }
export const 进行中不能关: Story = { args: { dismissible: false } }
