import type { Meta, StoryObj } from '@storybook/react-vite'
import { useState } from 'react'
import { Tabs } from './Tabs'

const meta = {
  title: '基础组件/Tabs 页签',
  component: Tabs,
  args: {
    label: '用户运营',
    value: 'list',
    onChange: () => {},
    items: [
      { value: 'list', label: '用户列表' },
      { value: 'groups', label: '用户组' },
      { value: 'bulk', label: '批量运营' },
      { value: 'devices', label: '设备', badge: 12 },
    ],
  },
  render: function Render(args) {
    const [value, setValue] = useState(args.value)
    return <Tabs {...args} value={value} onChange={setValue} />
  },
} satisfies Meta<typeof Tabs<string>>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 放不下横向滚动: Story = {
  decorators: [(Story) => <div style={{ maxWidth: 260 }}><Story /></div>],
}
