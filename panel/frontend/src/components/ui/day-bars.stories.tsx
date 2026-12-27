import type { Meta, StoryObj } from '@storybook/react-vite'
import { DayBars } from './day-bars'

const days = Array.from({ length: 30 }, (_, i) => ({
  date: `2026-11-${String(i + 1).padStart(2, '0')}`,
  amount: i % 6 === 2 ? 0 : 2400 * (1 + ((i * 7) % 11)),
  detail: `开通 ${1 + ((i * 7) % 11)} 份`,
}))

const meta = {
  title: '新组件/DayBars 每天金额',
  component: DayBars,
  args: { what: '付款', days },
} satisfies Meta<typeof DayBars>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 全是零: Story = { args: { days: days.map((d) => ({ ...d, amount: 0, detail: '开通 0 份' })) } }
