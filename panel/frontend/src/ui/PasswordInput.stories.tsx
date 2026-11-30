import type { Meta, StoryObj } from '@storybook/react-vite'
import { PasswordInput } from './PasswordInput'

const meta = {
  title: '基础组件/PasswordInput 密码框',
  component: PasswordInput,
  args: { label: '密码', autoComplete: 'current-password' },
  decorators: [(Story) => <div style={{ maxWidth: 360 }}><Story /></div>],
} satisfies Meta<typeof PasswordInput>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 出错: Story = { args: { defaultValue: 'short', error: '至少 8 位' } }
export const 禁用: Story = { args: { disabled: true, defaultValue: 'placeholder-pass' } }
