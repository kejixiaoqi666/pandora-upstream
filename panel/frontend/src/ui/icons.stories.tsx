import type { Meta, StoryObj } from '@storybook/react-vite'
import { IconCheck, IconChevronDown, IconClose, IconEye, IconEyeOff } from './icons'

function Gallery() {
  const icons = { IconCheck, IconChevronDown, IconClose, IconEye, IconEyeOff }
  return (
    <div style={{ display: 'flex', gap: 24 }}>
      {Object.entries(icons).map(([name, Icon]) => (
        <span key={name} style={{ display: 'inline-flex', flexDirection: 'column', alignItems: 'center', gap: 4 }}>
          <Icon size={20} />
          <code>{name}</code>
        </span>
      ))}
    </div>
  )
}

const meta = {
  title: '基础组件/icons 内置小图标',
  component: Gallery,
} satisfies Meta<typeof Gallery>

export default meta
type Story = StoryObj<typeof meta>

export const 全部: Story = {}
