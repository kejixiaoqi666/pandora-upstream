import type { Meta, StoryObj } from '@storybook/react-vite'
import { fn } from 'storybook/test'
import { Empty } from './Empty'
import { QueryView, type QueryLike } from './QueryView'

const q = (over: Partial<QueryLike<string[]>>): QueryLike<string[]> => ({ data: undefined, isPending: false, isError: false, error: null, refetch: fn(), ...over })

const meta = {
  title: '基础组件/QueryView 加载、出错与空',
  component: QueryView<string[]>,
  args: {
    query: q({ data: ['东京-IIJ-01', '香港-HKT-02'] }),
    empty: <Empty bare title="还没有节点" description="新建节点后，用一键安装命令把它接入面板。" />,
    children: (data: string[]) => (
      <ul>
        {data.map((d) => (
          <li key={d}>{d}</li>
        ))}
      </ul>
    ),
  },
} satisfies Meta<typeof QueryView<string[]>>

export default meta
type Story = StoryObj<typeof meta>

export const 有数据: Story = {}
export const 加载中: Story = { args: { query: q({ isPending: true }) } }
export const 出错: Story = { args: { query: q({ isError: true, error: new Error('boom') }) } }
export const 空: Story = { args: { query: q({ data: [] }) } }
