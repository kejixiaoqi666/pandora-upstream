// 提交失败后，滚到第一个出错的字段并聚焦（对比实验第 2 条、P1）。
// 出错字段统一带 aria-invalid="true"（ui/Field），所以不挑具体控件；前端校验与后端 422 两条路都用它。
// 多选这类整组出错的（如节点的权限组）在组上标 data-invalid，聚焦组里第一个能点的输入。
// 等两帧让 React 把 aria-invalid 渲染出来再找；没有出错字段就什么都不做（取消、提交成功时弹窗已关也会落空）。
// 减少动态效果时 scrollIntoView 的 smooth 自动退化，不另判。
export function focusFirstError(scope?: ParentNode): void {
  if (typeof document === 'undefined' || typeof requestAnimationFrame === 'undefined') return
  requestAnimationFrame(() =>
    requestAnimationFrame(() => {
      // 不传范围时在最上层打开的弹窗里找，没有弹窗就在整页找
      let root: ParentNode | null = scope ?? null
      if (root == null) {
        const dialogs = document.querySelectorAll<HTMLElement>('dialog[open]')
        root = dialogs.length > 0 ? dialogs[dialogs.length - 1]! : document
      }
      const el = root.querySelector<HTMLElement>('[aria-invalid="true"], [data-invalid]')
      if (!el) return
      const target = el.hasAttribute('data-invalid') ? (el.querySelector<HTMLElement>('input:not(:disabled)') ?? el) : el
      el.scrollIntoView({ block: 'center', behavior: 'smooth' })
      target.focus({ preventScroll: true })
    }),
  )
}
