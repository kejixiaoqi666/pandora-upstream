import type { Meta, StoryObj } from '@storybook/react-vite'
import { useState } from 'react'
import { Segmented } from './Segmented'

const meta = {
  title: '基础组件/Segmented 分段',
  component: Segmented,
  args: {
    label: '计费周期',
    value: 'm',
    onChange: () => {},
    options: [
      { value: 'm', label: '月付' },
      { value: 'q', label: '季付' },
      { value: 'y', label: '年付' },
    ],
  },
  render: function Render(args) {
    const [value, setValue] = useState(args.value)
    return <Segmented {...args} value={value} onChange={setValue} />
  },
} satisfies Meta<typeof Segmented<string>>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 小号: Story = { args: { size: 'sm' } }
