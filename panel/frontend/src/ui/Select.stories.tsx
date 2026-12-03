import type { Meta, StoryObj } from '@storybook/react-vite'
import { Select } from './Select'

const meta = {
  title: '基础组件/Select 下拉选择',
  component: Select,
  decorators: [(Story) => <div style={{ maxWidth: 320, minHeight: 200 }}><Story /></div>],
  args: {
    label: '支付方式',
    defaultValue: 'alipay',
    options: [
      { value: 'alipay', label: '支付宝' },
      { value: 'wxpay', label: '微信支付' },
      { value: 'balance', label: '余额（不足）', disabled: true },
    ],
  },
} satisfies Meta<typeof Select>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 占位: Story = { args: { defaultValue: undefined, placeholder: '选择支付方式' } }
export const 空值项: Story = { args: { defaultValue: '', emptyOption: '不限' } }
export const 出错: Story = { args: { defaultValue: undefined, placeholder: '选择支付方式', error: '请选择支付方式' } }
export const 禁用: Story = { args: { disabled: true } }
export const 小号: Story = { args: { size: 'sm' } }
