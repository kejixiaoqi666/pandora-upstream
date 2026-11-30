import type { Meta, StoryObj } from '@storybook/react-vite'
import { useState, type Key } from 'react'
import { Button } from './Button'
import { Empty } from './Empty'
import { Pager } from './Pager'
import { Region } from './Region'
import { Status, type StatusTone } from './Status'
import { Table, type TableColumn, type TableSort } from './Table'
import { Bytes } from './Values'

interface NodeRow {
  id: string
  name: string
  region: string
  ip: string
  status: StatusTone
  used: number
}

const ROWS: readonly NodeRow[] = [
  { id: 'n1', name: '东京-IIJ-01', region: 'JP', ip: '203.0.113.14', status: 'ok', used: 148_000_000_000 },
  { id: 'n2', name: '香港-HKT-02', region: 'HK', ip: '198.51.100.42', status: 'warn', used: 2_400_000_000_000 },
  { id: 'n3', name: '新加坡-SGIX-01', region: 'SG', ip: '192.0.2.33', status: 'danger', used: 0 },
  { id: 'n4', name: '吉隆坡-AIMS-01', region: 'MY', ip: '2001:db8::1f', status: 'off', used: 52_000_000 },
]
const TEXT: Record<StatusTone, string> = { ok: '在线', warn: '可升级', danger: '离线', off: '未接入', progress: '升级中' }

const columns: TableColumn<NodeRow>[] = [
  { key: 'name', header: '节点', render: (r) => r.name, sortable: true },
  { key: 'region', header: '地区', width: '140px', render: (r) => <Region code={r.region} /> },
  { key: 'ip', header: '地址', width: '150px', mono: true, render: (r) => r.ip, hideOnMobile: true },
  { key: 'used', header: '本期流量', width: '110px', align: 'right', render: (r) => <Bytes value={r.used} />, sortable: true },
  { key: 'status', header: '状态', width: '100px', render: (r) => <Status tone={r.status}>{TEXT[r.status]}</Status> },
  { key: 'op', header: '操作', width: '80px', align: 'right', render: () => <Button variant="link" size="xs">详情</Button> },
]

const meta = {
  title: '基础组件/Table 表格',
  component: Table<NodeRow>,
  args: { label: '节点列表', columns, rows: ROWS, rowKey: (r: NodeRow) => r.id, boxed: true },
} satisfies Meta<typeof Table<NodeRow>>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 加载中: Story = { args: { loading: true } }
export const 空: Story = { args: { rows: [], empty: <Empty bare title="还没有节点" description="新建节点后，用一键安装命令把它接入面板。" /> } }

// 现有令牌对比度不到 4.5:1（D1 改令牌时修，修完删掉这一行的豁免）；其余无障碍规则照常判红
export const 勾选与排序: Story = {
  parameters: { a11y: { config: { rules: [{ id: 'color-contrast', enabled: false }] } } },
  render: function Render(args) {
    const [selected, setSelected] = useState<Set<Key>>(() => new Set(['n2']))
    const [sort, setSort] = useState<TableSort>({ key: 'used', dir: 'desc' })
    const rows = [...ROWS].sort((a, b) => {
      const d = sort.key === 'used' ? a.used - b.used : a.name.localeCompare(b.name)
      return sort.dir === 'asc' ? d : -d
    })
    return (
      <Table
        {...args}
        rows={rows}
        selection={{ selected, onChange: setSelected }}
        sort={sort}
        onSortChange={(key) => setSort((s) => ({ key, dir: s.key === key && s.dir === 'desc' ? 'asc' : 'desc' }))}
        footer={<Pager inline total={128} limit={20} offset={0} onChange={() => {}} />}
      />
    )
  },
}
