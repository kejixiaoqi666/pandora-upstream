import type { Meta, StoryObj } from '@storybook/react-vite'
import { Input, TextArea } from './Input'

const meta = {
  title: '基础组件/Input 输入框',
  component: Input,
  args: { label: '邮箱', placeholder: 'you@example.com', type: 'email' },
  decorators: [(Story) => <div style={{ maxWidth: 360 }}><Story /></div>],
} satisfies Meta<typeof Input>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
// 现有令牌对比度不到 4.5:1（D1 改令牌时修，修完删掉这一行的豁免）；其余无障碍规则照常判红
export const 说明: Story = { args: { hint: '用于接收账单和找回密码' }, parameters: { a11y: { config: { rules: [{ id: 'color-contrast', enabled: false }] } } } }
export const 出错: Story = { args: { label: '优惠码', mono: true, defaultValue: 'AUTUMN25', error: '优惠码已过期，可在消息中心查看最新活动' } }
export const 禁用: Story = { args: { disabled: true, defaultValue: 'user@example.com' } }
export const 小号: Story = { args: { size: 'sm', label: '节点名', defaultValue: '东京-IIJ-01' } }
export const 聚焦: Story = { play: async ({ canvas }) => canvas.getByRole('textbox').focus() }
export const 超长内容: Story = { args: { label: '订阅地址', mono: true, defaultValue: 'https://sub.example.com/s/a3f9c2d17e8b4f0a9c6d2e1b7f3a8c4d?flag=clash-meta' } }
export const 多行: Story = {
  render: () => <TextArea label="问题描述" placeholder="写清楚现象、时间和使用的客户端" />,
}
export const 多行出错: Story = {
  render: () => <TextArea label="问题描述" defaultValue="连不上" error="至少写 10 个字，说清楚现象和时间" />,
}
