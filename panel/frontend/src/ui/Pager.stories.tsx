import type { Meta, StoryObj } from '@storybook/react-vite'
import { useState } from 'react'
import { Pager } from './Pager'

const meta = {
  title: '基础组件/Pager 分页',
  component: Pager,
  args: { total: 128, limit: 20, offset: 0, onChange: () => {} },
  render: function Render(args) {
    const [offset, setOffset] = useState(args.offset)
    return <Pager {...args} offset={offset} onChange={setOffset} />
  },
} satisfies Meta<typeof Pager>

export default meta
type Story = StoryObj<typeof meta>

export const 第一页: Story = {}
export const 最后一页: Story = { args: { offset: 120 } }
export const 一页放得下不显示: Story = { args: { total: 12 } }
