import type { Meta, StoryObj } from '@storybook/react-vite'
import { expect, userEvent, waitFor, within } from 'storybook/test'
import { Button } from './Button'
import { useToast } from './Toast'

function Demo() {
  const toast = useToast()
  return (
    <div style={{ display: 'flex', gap: 8 }}>
      <Button onClick={() => toast('已复制订阅地址')}>成功</Button>
      <Button onClick={() => toast('请填写标题', 'danger')}>错误</Button>
    </div>
  )
}

const meta = {
  title: '基础组件/Toast 提示',
  component: Demo,
} satisfies Meta<typeof Demo>

export default meta
type Story = StoryObj<typeof meta>

export const 默认: Story = {}
export const 弹出: Story = {
  play: async ({ canvas, canvasElement }) => {
    await userEvent.click(canvas.getByRole('button', { name: '成功' }))
    await waitFor(() => expect(within(canvasElement.ownerDocument.body).getByText('已复制订阅地址')).toBeVisible())
  },
}
