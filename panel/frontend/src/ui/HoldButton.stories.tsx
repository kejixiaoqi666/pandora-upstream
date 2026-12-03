import type { Meta, StoryObj } from '@storybook/react-vite'
import { expect, fn, userEvent, waitFor } from 'storybook/test'
import { HOLD_CONFIRM_MS } from '../styles/design-tokens'
import { HoldButton } from './HoldButton'

const meta = {
  title: '确认/HoldButton 长按确认',
  component: HoldButton,
  args: { children: '按住删除', confirmAgainLabel: '再点一次确认删除', onConfirm: fn() },
  parameters: {
    docs: {
      description: {
        component: `不可撤销的操作统一用它：按住 ${HOLD_CONFIRM_MS / 1000} 秒进度走满才执行，中途松开退回 0。键盘按住空格或回车等效；读屏等辅助技术的点击改成两次确认。可撤销的操作不要用。`,
      },
    },
  },
} satisfies Meta<typeof HoldButton>

export default meta
type Story = StoryObj<typeof meta>

const button = (canvas: { getByRole: (role: 'button') => HTMLElement }) => canvas.getByRole('button') as HTMLButtonElement
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms))
// 指针按下 / 松开直接派发原生事件：userEvent 的每次调用会被 Storybook 的交互记录拖慢几百毫秒，量不准时长
const press = (el: HTMLElement) => el.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true, button: 0, pointerId: 1, isPrimary: true }))
const key = (el: HTMLElement, type: 'keydown' | 'keyup', repeat = false) =>
  el.dispatchEvent(new KeyboardEvent(type, { bubbles: true, cancelable: true, key: ' ', code: 'Space', repeat }))
const lift = (el: HTMLElement) => el.dispatchEvent(new PointerEvent('pointerup', { bubbles: true, button: 0, pointerId: 1, isPrimary: true }))

export const 默认: Story = {}

export const 按住中: Story = { args: { previewProgress: 0.55 } }

export const 完成: Story = {
  args: { onConfirm: fn(async () => {}), doneLabel: '已删除' },
  play: async ({ canvas }) => {
    const b = button(canvas)
    b.focus()
    await userEvent.keyboard('{Enter>}')
    await waitFor(() => expect(b).toHaveTextContent('已删除'), { timeout: HOLD_CONFIRM_MS + 1000 })
    expect(b).toHaveAttribute('aria-disabled', 'true')
    await userEvent.keyboard('{/Enter}')
  },
}

export const 禁用: Story = { args: { disabled: true } }

export const 执行中: Story = { args: { busy: true } }

/** onConfirm 抛错：按钮退回初始状态、可以再按；错误文字由调用方显示（见 DangerConfirm 的「执行失败」）。 */
export const 失败: Story = {
  args: { onConfirm: fn(async () => Promise.reject(new Error('节点仍有在线用户'))) },
  play: async ({ canvas, args }) => {
    const b = button(canvas)
    b.focus()
    await userEvent.keyboard('{Enter>}')
    await waitFor(() => expect(args.onConfirm).toHaveBeenCalledTimes(1), { timeout: HOLD_CONFIRM_MS + 1000 })
    await userEvent.keyboard('{/Enter}')
    await waitFor(() => expect(b).toBeEnabled())
    expect(b).toHaveAttribute('data-phase', 'idle')
  },
}

export const 减少动效: Story = { args: { reducedMotion: true, previewProgress: 0.55 } }

export const 舒适密度大按钮: Story = { args: { size: 'md' }, globals: { density: 'comfortable', app: 'customer' } }

// --- 交互测试：规划「Storybook」一节的四条 ----------------------------------

/** 按不满时长：中途松开不触发，进度退回 0 */
export const 测试按不满不触发: Story = {
  tags: ['!autodocs'],
  play: async ({ canvas, args }) => {
    const b = button(canvas)
    press(b)
    await sleep(HOLD_CONFIRM_MS * 0.5)
    lift(b)
    await sleep(HOLD_CONFIRM_MS)
    expect(args.onConfirm).not.toHaveBeenCalled()
    expect(b).toHaveAttribute('data-phase', 'idle')
  },
}

/** 按满：只触发一次，继续按着、再点也不重复 */
export const 测试按满只触发一次: Story = {
  tags: ['!autodocs'],
  args: { onConfirm: fn(async () => {}) },
  play: async ({ canvas, args }) => {
    const b = button(canvas)
    press(b)
    await waitFor(() => expect(args.onConfirm).toHaveBeenCalledTimes(1), { timeout: HOLD_CONFIRM_MS + 1000 })
    await sleep(HOLD_CONFIRM_MS)
    lift(b)
    await userEvent.click(b)
    expect(args.onConfirm).toHaveBeenCalledTimes(1)
  },
}

/** 键盘：按住空格同样计时；按键连发不算多次；提前松开不触发 */
export const 测试键盘按住等效: Story = {
  tags: ['!autodocs'],
  args: { onConfirm: fn(async () => {}) },
  play: async ({ canvas, args }) => {
    const b = button(canvas)
    b.focus()
    // 短按：松开即取消
    key(b, 'keydown')
    await sleep(HOLD_CONFIRM_MS * 0.4)
    key(b, 'keyup')
    await sleep(HOLD_CONFIRM_MS)
    expect(args.onConfirm).not.toHaveBeenCalled()
    expect(b).toHaveAttribute('data-phase', 'idle')
    // 按住（带 5 次系统连发）：走满只触发一次
    key(b, 'keydown')
    for (let i = 0; i < 5; i++) {
      await sleep(30)
      key(b, 'keydown', true)
    }
    await waitFor(() => expect(args.onConfirm).toHaveBeenCalledTimes(1), { timeout: HOLD_CONFIRM_MS + 1000 })
    key(b, 'keyup')
    expect(args.onConfirm).toHaveBeenCalledTimes(1)
  },
}

/** 辅助技术的点击（没有按住过程，detail 为 0）：第一次变成「再点一次确认删除」，第二次才执行 */
export const 测试辅助技术两次确认: Story = {
  tags: ['!autodocs'],
  play: async ({ canvas, args }) => {
    const b = button(canvas)
    b.click()
    await waitFor(() => expect(b).toHaveTextContent('再点一次确认删除'))
    expect(args.onConfirm).not.toHaveBeenCalled()
    expect(canvas.getByRole('status')).toHaveTextContent('再点一次确认删除')
    b.click()
    await waitFor(() => expect(args.onConfirm).toHaveBeenCalledTimes(1))
  },
}
