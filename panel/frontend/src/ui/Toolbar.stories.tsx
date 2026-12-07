import { Add01Icon } from '@hugeicons-pro/core-stroke-rounded'
import type { Meta, StoryObj } from '@storybook/react-vite'
import { expect, waitFor } from 'storybook/test'
import { navigate, useHashLocation } from '../core/router'
import { Button } from './Button'
import { SearchField, Toolbar } from './Toolbar'

const meta = {
  title: '基础组件/Toolbar 工具条',
  component: Toolbar,
  args: {
    children: <SearchField aria-label="搜索节点" placeholder="名称、地址或标签" value="" onChange={() => {}} />,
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
export const 搜索窄: Story = { args: { children: <SearchField aria-label="搜索" placeholder="搜索" width={180} value="" onChange={() => {}} /> } }

/** 搜索词存在地址里（同套餐页）：地址更新是异步的 hashchange，搜索框不能等它回来才显示刚敲的字 */
function HashSearch() {
  const q = useHashLocation().query.get('q') ?? ''
  return (
    <Toolbar end={<output aria-label="已生效的搜索词">{q}</output>}>
      <SearchField aria-label="搜索套餐" placeholder="名称或代码" value={q} onChange={(next) => navigate('/plans', { replace: true, query: { q: next || undefined } })} />
    </Toolbar>
  )
}

// 照浏览器里中文输入法的事件顺序：compositionstart → 每拼一个字母一次 input（isComposing）→ 选字后最后一次 input → compositionend
const setNative = (el: HTMLInputElement, value: string) => Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(el, value)
const imeInput = (el: HTMLInputElement, value: string, isComposing: boolean) => {
  setNative(el, value)
  el.dispatchEvent(new InputEvent('input', { bubbles: true, isComposing, inputType: 'insertCompositionText', data: value }))
}

export const 输入法拼字: Story = {
  args: { children: null },
  render: () => <HashSearch />,
  play: async ({ canvasElement }) => {
    history.replaceState(null, '', '#/plans')
    const box = canvasElement.querySelector<HTMLInputElement>('input[type="search"]')!
    const applied = canvasElement.querySelector('output')!
    box.focus()
    box.dispatchEvent(new CompositionEvent('compositionstart', { bubbles: true, data: '' }))
    for (const typed of ['n', 'ni', 'nih', 'niha', 'nihao']) {
      imeInput(box, typed, true)
      // 输入法写进框里的拼音不能被改回去：一改，浏览器就把这次拼字作废了
      await expect(box.value).toBe(typed)
      await new Promise((r) => setTimeout(r, 20))
      await expect(box.value).toBe(typed)
      // 还在拼音阶段，不拿字母去筛
      await expect(applied.textContent).toBe('')
    }
    imeInput(box, '你好', true)
    box.dispatchEvent(new CompositionEvent('compositionend', { bubbles: true, data: '你好' }))
    await waitFor(() => expect(applied.textContent).toBe('你好'))
    await expect(box.value).toBe('你好')
    history.replaceState(null, '', '#/')
  },
}
