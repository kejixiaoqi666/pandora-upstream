import type { Meta, StoryObj } from '@storybook/react-vite'
import { expect, fn, userEvent, waitFor, within } from 'storybook/test'
import { Menu } from './Menu'

const meta = {
  title: '基础组件/Menu 菜单',
  component: Menu,
  parameters: { layout: 'padded' },
  decorators: [(Story) => <div style={{ minHeight: 280 }}><Story /></div>],
  args: {
    label: '更多操作',
    trigger: '更多',
    entries: [
      { key: 'edit', label: '编辑', onSelect: fn() },
      { key: 'copy', label: '复制接入命令', hint: '⌘C', onSelect: fn() },
      { key: 'hide', kind: 'toggle', label: '在订阅里显示', checked: true, onChange: fn() },
      { key: 'sep', kind: 'separator' },
      { key: 'del', label: '删除', danger: true, onSelect: fn() },
      { key: 'off', label: '吊销身份（未接入）', disabled: true, onSelect: fn() },
    ],
  },
} satisfies Meta<typeof Menu>

export default meta
type Story = StoryObj<typeof meta>

export const 收起: Story = {}

export const 展开: Story = {
  play: async ({ canvas, canvasElement }) => {
    await userEvent.click(canvas.getByRole('button', { name: '更多' }))
    const menu = await within(canvasElement).findByRole('menu')
    // 打开有入场动画，第一帧还是透明的
    await waitFor(() => expect(menu).toBeVisible())
    expect(within(menu).getAllByRole('menuitem').length).toBeGreaterThan(0)
  },
}

export const 单选一行: Story = {
  args: {
    open: true,
    entries: [{ key: 'theme', kind: 'choice', label: '外观', value: 'light', onChange: fn(), options: [{ value: 'light', label: '浅色' }, { value: 'dark', label: '深色' }] }],
  },
}
