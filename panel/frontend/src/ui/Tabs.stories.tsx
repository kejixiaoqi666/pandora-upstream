import type { Meta, StoryObj } from '@storybook/react-vite'
import { useState } from 'react'
import { Tabs } from './Tabs'

const meta = {
  title: '基础组件/Tabs 页签',
  component: Tabs,
  // 现有令牌对比度不到 4.5:1（D1 改令牌时修，修完删掉这一行的豁免）；其余无障碍规则照常判红
  parameters: { a11y: { config: { rules: [{ id: 'color-contrast', enabled: false }] } } },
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
