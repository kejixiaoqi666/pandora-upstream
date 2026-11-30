import type { Meta, StoryObj } from '@storybook/react-vite'
import css from './DisplayRules.module.css'
import { Status } from './Status'

const meta = {
  title: '显示规范/Status 状态',
  component: Status,
  args: { tone: 'ok', children: '在线' },
} satisfies Meta<typeof Status>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}

export const 五种: Story = {
  render: () => (
    <ul className={css.rows}>
      <li><Status tone="ok">正常 · 在线</Status></li>
      <li><Status tone="warn">提醒</Status></li>
      <li><Status tone="danger">故障 · 离线</Status></li>
      <li><Status tone="off">未接入 · 已下线</Status></li>
      <li><Status tone="progress">进行中</Status></li>
    </ul>
  ),
}

export const 超长文字: Story = { args: { tone: 'warn', children: '证书 7 天后过期，自动续期失败三次' } }
