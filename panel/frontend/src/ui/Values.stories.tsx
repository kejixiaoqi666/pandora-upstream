import type { Meta, StoryObj } from '@storybook/react-vite'
import { expect } from 'storybook/test'
import css from './DisplayRules.module.css'
import { Bytes, EmptyValue, Money, Percent, Time } from './Values'

const meta = {
  title: '显示规范/数值与时间',
  parameters: { layout: 'padded' },
} satisfies Meta

export default meta
type Story = StoryObj<typeof meta>

const NOW = new Date(2026, 10, 30, 14, 5, 0)

export const 金额: Story = {
  render: () => (
    <ul className={css.rows}>
      <li><span>实付</span><Money minor={89900} /></li>
      <li><span>退款</span><Money minor={-4120} /></li>
      <li><span>大额</span><Money minor={123456789} /></li>
      <li><span>未知</span><Money minor={null} /></li>
    </ul>
  ),
}

export const 容量: Story = {
  render: () => (
    <ul className={css.rows}>
      <li><span>512 字节</span><Bytes value={512} /></li>
      <li><span>1.5 GiB</span><Bytes value={1610612736} /></li>
      <li><span>超过 2^53 的十进制串</span><Bytes value="18446744073709551615" /></li>
      <li><span>未知</span><Bytes value={null} /></li>
    </ul>
  ),
}

export const 百分比: Story = {
  render: () => (
    <ul className={css.rows}>
      <li><span>0.4249</span><Percent ratio={0.4249} /></li>
      <li><span>0.004</span><Percent ratio={0.004} /></li>
      <li><span>0</span><Percent ratio={0} /></li>
      <li><span>未知</span><Percent ratio={null} /></li>
    </ul>
  ),
}

export const 时间: Story = {
  render: () => (
    <ul className={css.rows}>
      <li><span>刚刚</span><Time at={new Date(NOW.getTime() - 20_000)} now={NOW} /></li>
      <li><span>3 分钟前</span><Time at={new Date(NOW.getTime() - 180_000)} now={NOW} /></li>
      <li><span>昨天</span><Time at={new Date(2026, 10, 29, 14, 5)} now={NOW} /></li>
      <li><span>更早</span><Time at={new Date(2026, 9, 3, 8, 30)} now={NOW} /></li>
      <li><span>到期</span><Time at={new Date(2027, 0, 7)} now={NOW} variant="expiry" /></li>
      <li><span>绝对</span><Time at={new Date(2026, 10, 30, 14, 5)} variant="absolute" /></li>
      <li><span>未知</span><Time at={null} /></li>
    </ul>
  ),
  play: async ({ canvasElement }) => {
    const times = canvasElement.querySelectorAll('time')
    expect(times.length).toBe(6)
    times.forEach((t) => expect(t.getAttribute('datetime')).toMatch(/^\d{4}-\d{2}-\d{2}T/))
  },
}

export const 空值: Story = {
  render: () => <EmptyValue />,
  play: async ({ canvas }) => {
    // 读屏读作「无」，看见的是「—」
    expect(canvas.getByText('无')).toBeInTheDocument()
  },
}
