import type { Meta, StoryObj } from '@storybook/react-vite'
import { fn } from 'storybook/test'
import { Button } from './Button'
import { ConfirmModal } from './ConfirmModal'
import { Modal } from './Modal'

const meta = {
  title: '基础组件/Modal 弹窗',
  component: Modal,
  tags: ['!autodocs'],
  parameters: { layout: 'fullscreen' },
  args: {
    open: true,
    onClose: fn(),
    title: '导入到客户端',
    children: '订阅地址会交给客户端，导入后在客户端里选择节点即可。',
    actions: (
      <>
        <Button size="dialog">稍后</Button>
        <Button size="dialog" variant="primary">打开 Clash</Button>
      </>
    ),
  },
} satisfies Meta<typeof Modal>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 带说明: Story = { args: { subtitle: '支持 Clash、sing-box 与 Shadowrocket' } }
export const 宽: Story = { args: { size: 640, divided: true } }
export const 进行中不能关: Story = { args: { dismissible: false } }
export const 手机宽度: Story = { globals: { viewport: { value: 'mobile1', isRotated: false } } }

/** 可撤销或不危险的确认用 ConfirmModal；不可撤销的用 DangerConfirm */
export const 普通确认: Story = {
  render: () => (
    <ConfirmModal open title="退出登录？" body="当前设备需要重新登录，订阅地址不受影响。" confirmLabel="退出" onCancel={fn()} onConfirm={fn()} />
  ),
}
