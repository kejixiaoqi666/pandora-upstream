import { Add01Icon } from '@hugeicons-pro/core-stroke-rounded'
import type { Meta, StoryObj } from '@storybook/react-vite'
import { Button } from './Button'
import { SearchField, Toolbar } from './Toolbar'

const meta = {
  title: '基础组件/Toolbar 工具条',
  component: Toolbar,
  args: {
    children: <SearchField aria-label="搜索节点" placeholder="名称、地址或标签" />,
    end: (
      <Button variant="primary" icon={Add01Icon}>
        新建节点
      </Button>
    ),
  },
} satisfies Meta<typeof Toolbar>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 只有搜索: Story = { args: { end: undefined } }
export const 搜索窄: Story = { args: { children: <SearchField aria-label="搜索" placeholder="搜索" width={180} /> } }
