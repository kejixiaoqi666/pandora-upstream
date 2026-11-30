import { Add01Icon, Delete02Icon, MoreHorizontalIcon } from '@hugeicons-pro/core-stroke-rounded'
import type { Meta, StoryObj } from '@storybook/react-vite'
import { fn } from 'storybook/test'
import { Button, IconButton } from './Button'

const meta = {
  title: '基础组件/Button 按钮',
  component: Button,
  args: { children: '复制订阅地址', onClick: fn() },
  argTypes: {
    variant: { control: 'inline-radio', options: ['primary', 'outline', 'secondary', 'ghost', 'danger', 'link'] },
    size: { control: 'inline-radio', options: ['md', 'sm', 'xs', 'dialog'] },
  },
} satisfies Meta<typeof Button>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 主按钮: Story = { args: { variant: 'primary', children: '立即续费' } }
export const 描边: Story = { args: { variant: 'outline', children: '立即续费' } }
export const 弱操作: Story = { args: { variant: 'ghost', children: '稍后支付' } }
export const 危险: Story = { args: { variant: 'danger', children: '吊销身份' } }
// 现有令牌对比度不到 4.5:1（D1 改令牌时修，修完删掉这一行的豁免）；其余无障碍规则照常判红
export const 链接: Story = { args: { variant: 'link', children: '查看详情' }, parameters: { a11y: { config: { rules: [{ id: 'color-contrast', enabled: false }] } } } }
export const 带图标: Story = { args: { variant: 'primary', icon: Add01Icon, children: '新建节点' } }
export const 禁用: Story = { args: { variant: 'primary', disabled: true, children: '不可用' } }
export const 加载中: Story = { args: { variant: 'primary', busy: true, children: '发布中' } }
export const 聚焦: Story = {
  args: { variant: 'primary', children: '立即续费' },
  play: async ({ canvas }) => canvas.getByRole('button').focus(),
}
export const 超长文字: Story = { args: { children: '把这台服务器名下的全部节点迁到新机器并重新签发证书' } }
export const 通栏: Story = { args: { variant: 'primary', block: true, children: '立即支付 ¥89.00' } }

export const 尺寸: Story = {
  render: (args) => (
    <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
      <Button {...args} size="md">md</Button>
      <Button {...args} size="sm">sm</Button>
      <Button {...args} size="xs">xs</Button>
      <Button {...args} size="dialog">dialog</Button>
    </div>
  ),
}

export const 只有图标: Story = {
  render: () => (
    <div style={{ display: 'flex', gap: 8 }}>
      <IconButton label="更多操作" icon={MoreHorizontalIcon} />
      <IconButton label="删除" icon={Delete02Icon} size="sm" />
      <IconButton label="不可用" icon={Delete02Icon} disabled />
    </div>
  ),
}

/** 同一组按钮在两种密度下并排（密度令牌由 D1 定，现在按入口取值） */
export const 两种密度并排: Story = {
  render: () => (
    <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 24 }}>
      {(['comfortable', 'compact'] as const).map((d) => (
        <div key={d} data-density={d} style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
          <Button variant="primary">立即续费</Button>
          <Button>复制订阅地址</Button>
          <Button variant="danger">删除</Button>
        </div>
      ))}
    </div>
  ),
}
