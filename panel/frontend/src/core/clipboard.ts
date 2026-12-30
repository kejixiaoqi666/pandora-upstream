/**
 * 复制到剪贴板。navigator.clipboard 只在安全上下文可用（面板可能跑在明文 HTTP 上），
 * 退回隐藏 textarea + execCommand('copy')；都失败返回 false，由调用方提示手动复制。
 */
export async function copyText(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    // 落到下面的兜底
  }
  // 模态 <dialog>（showModal）打开时它外面整页 inert，挂在 body 下的 textarea 拿不到焦点、选不中，
  // 所以挂进当前打开的 dialog：先找点按钮所在的那个，没有就取最后打开的（叠着时在最上面）
  const prev = document.activeElement instanceof HTMLElement ? document.activeElement : null
  const dialogs = document.querySelectorAll('dialog[open]')
  const host = prev?.closest('dialog[open]') ?? dialogs[dialogs.length - 1] ?? document.body
  const area = document.createElement('textarea')
  area.value = text
  area.setAttribute('readonly', '')
  area.setAttribute('aria-hidden', 'true')
  area.tabIndex = -1
  area.style.position = 'fixed'
  area.style.top = '0'
  area.style.left = '0'
  area.style.opacity = '0'
  host.appendChild(area)
  area.focus({ preventScroll: true })
  area.select()
  try {
    return document.execCommand('copy')
  } catch {
    return false
  } finally {
    area.remove()
    // 焦点还给原来的按钮，弹层里的焦点不丢到 body
    prev?.focus({ preventScroll: true })
  }
}
