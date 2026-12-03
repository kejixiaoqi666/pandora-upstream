import type { Meta, StoryObj } from '@storybook/react-vite'
import { StatStrip } from './StatStrip'
import { Money } from './Values'

const meta = {
  title: '基础组件/StatStrip 统计条',
  component: StatStrip,
  args: {
    label: '礼品卡统计',
    items: [
      { label: '已发出', value: '1,240' },
      { label: '已兑换', value: '903' },
      { label: '兑换金额', value: <Money minor={8_120_000} /> },
      { label: '已作废', value: '12' },
    ],
  },
} satisfies Meta<typeof StatStrip>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 加载中: Story = { args: { items: undefined } }
