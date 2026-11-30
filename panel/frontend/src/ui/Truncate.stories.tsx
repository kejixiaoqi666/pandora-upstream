import type { Meta, StoryObj } from '@storybook/react-vite'
import { expect, userEvent, waitFor } from 'storybook/test'
import { Truncate } from './Truncate'

const meta = {
  title: '显示规范/Truncate 截断',
  component: Truncate,
  decorators: [(Story) => <div style={{ width: 220 }}><Story /></div>],
  args: { text: '这台机器在机房迁移名单里，月底前换到新机柜，换完记得改接入地址' },
} satisfies Meta<typeof Truncate>

export default meta
type Story = StoryObj<typeof meta>

/** 放不下：末尾省略，键盘能聚焦，聚焦就显示全文 */
export const 末尾截断: Story = {
  play: async ({ canvasElement, args }) => {
    await userEvent.tab()
    const tip = canvasElement.ownerDocument.querySelector('[role="tooltip"]')
    await waitFor(() => expect(tip).toBeVisible())
    expect(tip).toHaveTextContent(args.text)
  },
}

export const 放得下不截: Story = { args: { text: '东京-IIJ-01' } }

export const 中间截断: Story = { args: { text: 'a3f9c2d17e8b4f0a9c6d2e1b7f3a8c4d', middle: true, mono: true } }

export const 超长英文: Story = { args: { text: 'United-States-California-Los-Angeles-Downtown-Edge-01', mono: true } }
