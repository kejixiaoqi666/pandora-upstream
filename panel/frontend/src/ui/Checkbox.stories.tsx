import type { Meta, StoryObj } from '@storybook/react-vite'
import { Checkbox } from './Checkbox'

const meta = {
  title: '基础组件/Checkbox 复选框',
  component: Checkbox,
  args: { label: '同时停用名下节点' },
} satisfies Meta<typeof Checkbox>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 已勾选: Story = { args: { defaultChecked: true } }
export const 部分: Story = { args: { indeterminate: true } }
export const 禁用: Story = { args: { disabled: true } }
export const 小号: Story = { args: { small: true, 'aria-label': '选择这一行', label: undefined } }
export const 聚焦: Story = { play: async ({ canvas }) => canvas.getByRole('checkbox').focus() }
