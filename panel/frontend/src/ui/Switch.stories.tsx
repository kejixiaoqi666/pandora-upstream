import type { Meta, StoryObj } from '@storybook/react-vite'
import { Switch } from './Switch'

const meta = {
  title: '基础组件/Switch 开关',
  component: Switch,
  args: { label: '在订阅里显示' },
} satisfies Meta<typeof Switch>

export default meta
type Story = StoryObj<typeof meta>

export const 打开: Story = { args: { defaultChecked: true } }
export const 关闭: Story = { args: { defaultChecked: false } }
export const 禁用: Story = { args: { disabled: true } }
export const 危险: Story = { args: { tone: 'danger', label: '暂停新用户注册', defaultChecked: true } }
export const 聚焦: Story = { play: async ({ canvas }) => canvas.getByRole('switch').focus() }
