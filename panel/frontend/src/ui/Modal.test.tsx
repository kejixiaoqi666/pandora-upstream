import type { ReactElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { Button } from './Button'
import { ConfirmModal, HoldDangerConfirms } from './ConfirmModal'
import { Modal } from './Modal'

const html = (node: ReactElement) => renderToStaticMarkup(node)
const noop = () => {}

describe('Modal', () => {
  it('size={640} renders panel with width:640px', () => {
    const out = html(<Modal open onClose={noop} title="测试" size={640} />)
    expect(out).toMatch(/style="[^"]*width:\s*640px[^"]*"/)
  })

  it('size="md" resolves to width:560px', () => {
    const out = html(<Modal open onClose={noop} title="测试" size="md" />)
    expect(out).toMatch(/style="[^"]*width:\s*560px[^"]*"/)
  })

  it('defaults to width:400px when size is omitted', () => {
    const out = html(<Modal open onClose={noop} title="测试" />)
    expect(out).toMatch(/style="[^"]*width:\s*400px[^"]*"/)
  })

  it('renders subtitle after title in head', () => {
    const out = html(<Modal open onClose={noop} title="主标题" subtitle="副标题说明" />)
    const titleIndex = out.indexOf('主标题')
    const subtitleIndex = out.indexOf('副标题说明')
    expect(titleIndex).toBeGreaterThan(-1)
    expect(subtitleIndex).toBeGreaterThan(titleIndex)
  })

  it('renders footer when footerStart or actions are provided', () => {
    const both = html(
      <Modal
        open
        onClose={noop}
        title="测试"
        footerStart={<Button>作废</Button>}
        actions={<Button>保存</Button>}
      />,
    )
    expect(both).toContain('作废')
    expect(both).toContain('保存')

    const onlyStart = html(
      <Modal open onClose={noop} title="测试" footerStart={<Button>作废</Button>} />,
    )
    expect(onlyStart).toContain('作废')
  })

  it('tall applies tall class to panel', () => {
    const out = html(<Modal open onClose={noop} title="详情" tall />)
    expect(out).toMatch(/class="[^"]*tall[^"]*"/)
  })

  it('后台包了 HoldDangerConfirms：危险确认改成长按，普通确认不变；用户端不包，照旧点一下', () => {
    const danger = <ConfirmModal open title="删除套餐？" body="删除后不能恢复。" confirmLabel="删除套餐" tone="danger" onConfirm={noop} onCancel={noop} />
    const plain = <ConfirmModal open title="发布路由？" body="发到全部节点。" confirmLabel="发布" onConfirm={noop} onCancel={noop} />
    const admin = html(<HoldDangerConfirms value={true}>{danger}{plain}</HoldDangerConfirms>)
    expect(admin).toContain('按住删除套餐')
    expect(admin).not.toMatch(/>删除套餐</)
    expect(admin).toMatch(/>发布</)
    expect(admin).not.toContain('按住发布')
    const customer = html(danger)
    expect(customer).not.toContain('按住')
    expect(customer).toContain('删除套餐')
    // 「确认停用」写成「按住停用」，不是「按住确认停用」
    expect(html(<HoldDangerConfirms value={true}><ConfirmModal open title="停用 ECH？" body="x" confirmLabel="确认停用" tone="danger" onConfirm={noop} onCancel={noop} /></HoldDangerConfirms>)).toContain('按住停用')
  })
})
