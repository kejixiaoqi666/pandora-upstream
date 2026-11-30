import type { Meta, StoryObj } from '@storybook/react-vite'
import { useState, type ComponentProps } from 'react'
import { expect, fn, userEvent, waitFor, within } from 'storybook/test'
import { HOLD_CONFIRM_MS } from '../styles/design-tokens'
import { Button } from './Button'
import { DangerConfirm } from './DangerConfirm'
import { useToast } from './Toast'

const meta = {
  title: '确认/DangerConfirm 危险确认弹窗',
  component: DangerConfirm,
  // 弹窗铺满视口，文档页里多个同时打开会叠在一起：只看单个 story
  tags: ['!autodocs'],
  parameters: { layout: 'fullscreen' },
  args: {
    open: true,
    onClose: fn(),
    title: '删除节点「东京 01」',
    consequence: '节点会从所有订阅里消失，用户下次刷新订阅后就连不上它。',
    keeps: '历史流量、账本和审计记录照常保留，订单里仍显示它当时的名字。',
    risks: [],
    confirmLabel: '按住删除',
    confirmAgainLabel: '再点一次确认删除',
    onConfirm: fn(async () => {}),
  },
} satisfies Meta<typeof DangerConfirm>

export default meta
type Story = StoryObj<typeof meta>

const body = () => within(document.body)

export const 没有风险: Story = {
  play: async () => {
    // 打开时焦点在「取消」
    await waitFor(() => expect(body().getByRole('button', { name: '取消' })).toHaveFocus())
  },
}

export const 一条风险: Story = {
  args: { risks: [{ title: '还有 12 人在线', detail: '删除后他们会在下次刷新订阅时失去这条线路。' }] },
}

export const 多条风险: Story = {
  args: {
    risks: [
      { title: '还有 12 人在线' },
      { title: '权限组「日本」会空', detail: '它绑着在售套餐「标准版」，删除后买这个套餐的人没有日本线路。' },
      { title: '有人单独买了它', detail: '3 人的节点授权没到期，会按剩余天数退到余额，合计 ¥41.20。' },
    ],
  },
}

export const 带原因框: Story = { args: { reason: {} } }

export const 预检中: Story = { args: { risks: undefined } }

export const 手机宽度: Story = {
  args: { risks: [{ title: '还有 12 人在线' }], reason: {} },
  globals: { viewport: { value: 'mobile1', isRotated: false }, density: 'comfortable', app: 'customer' },
}

/** 按满后执行失败：错误和请求号留在弹窗里，按钮复原可以再按，弹窗不关 */
export const 执行失败: Story = {
  args: {
    onConfirm: fn(async () => {
      throw Object.assign(new Error('节点正在被链式中转使用，先在链式组里换掉它。'), { requestId: 'req-0f3a9c' })
    }),
  },
  play: async ({ args }) => {
    const hold = body().getByRole('button', { name: /按住删除/ })
    hold.focus()
    hold.dispatchEvent(new KeyboardEvent('keydown', { bubbles: true, cancelable: true, key: 'Enter' }))
    await waitFor(() => expect(body().getByRole('alert')).toHaveTextContent('链式中转'), { timeout: HOLD_CONFIRM_MS + 1500 })
    hold.dispatchEvent(new KeyboardEvent('keyup', { bubbles: true, cancelable: true, key: 'Enter' }))
    expect(body().getByRole('alert')).toHaveTextContent('req-0f3a9c')
    expect(args.onClose).not.toHaveBeenCalled()
    await waitFor(() => expect(hold).toBeEnabled())
  },
}

/** 原因选填：填了就随确认交给 onConfirm（去掉首尾空白） */
export const 原因随确认提交: Story = {
  tags: ['!autodocs'],
  args: { reason: {} },
  play: async ({ args }) => {
    await userEvent.type(body().getByRole('textbox', { name: '原因（选填）' }), '  机房到期  ')
    const hold = body().getByRole('button', { name: /按住删除/ })
    hold.focus()
    hold.dispatchEvent(new KeyboardEvent('keydown', { bubbles: true, cancelable: true, key: 'Enter' }))
    await waitFor(() => expect(args.onConfirm).toHaveBeenCalledWith('机房到期'), { timeout: HOLD_CONFIRM_MS + 1500 })
    hold.dispatchEvent(new KeyboardEvent('keyup', { bubbles: true, cancelable: true, key: 'Enter' }))
  },
}

/** 页面里的用法：点「删除」打开，确认成功后关闭（调用方负责关闭并提示） */
export const 页面里的用法: Story = {
  args: { open: false },
  render: function Render(args) {
    return <Demo {...args} />
  },
}

function Demo(args: ComponentProps<typeof DangerConfirm>) {
  const [open, setOpen] = useState(false)
  const toast = useToast()
  return (
    <div style={{ padding: 24 }}>
      <Button variant="danger" onClick={() => setOpen(true)}>
        删除节点
      </Button>
      <DangerConfirm
        {...args}
        open={open}
        onClose={() => setOpen(false)}
        onConfirm={async () => {
          await new Promise((r) => setTimeout(r, 600))
          setOpen(false)
          toast('已删除「东京 01」')
        }}
      />
    </div>
  )
}
