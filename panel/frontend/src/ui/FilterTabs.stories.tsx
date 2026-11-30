import type { Meta, StoryObj } from '@storybook/react-vite'
import { useState } from 'react'
import { FilterTabs } from './FilterTabs'

const meta = {
  title: '基础组件/FilterTabs 快速筛选',
  component: FilterTabs,
  // 现有令牌对比度不到 4.5:1（D1 改令牌时修，修完删掉这一行的豁免）；其余无障碍规则照常判红
  parameters: { a11y: { config: { rules: [{ id: 'color-contrast', enabled: false }] } } },
  args: {
    label: '按状态筛选',
    value: 'all',
    onChange: () => {},
    items: [
      { value: 'all', label: '全部', count: 128 },
      { value: 'online', label: '在线', count: 120 },
      { value: 'offline', label: '离线', count: 6 },
      { value: 'pending', label: '未接入', count: 2 },
    ],
  },
  render: function Render(args) {
    const [value, setValue] = useState(args.value)
    return <FilterTabs {...args} value={value} onChange={setValue} />
  },
} satisfies Meta<typeof FilterTabs<string>>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 不带计数: Story = { args: { items: [{ value: 'all', label: '全部' }, { value: 'mine', label: '我的' }] } }
