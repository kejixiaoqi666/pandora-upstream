import type { Meta, StoryObj } from '@storybook/react-vite'
import { Card } from './Card'
import { Skeleton } from './Skeleton'

const meta = {
  title: '基础组件/Skeleton 骨架',
  component: Skeleton,
  args: { width: '60%' },
} satisfies Meta<typeof Skeleton>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 卡片里: Story = {
  render: () => (
    <Card>
      <Skeleton width="30%" />
      <Skeleton width="55%" height={28} />
      <Skeleton height={8} />
      <Skeleton width="75%" />
    </Card>
  ),
}
