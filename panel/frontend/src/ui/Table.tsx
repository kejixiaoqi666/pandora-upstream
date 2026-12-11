import { Fragment, type Key, type KeyboardEvent, type MouseEvent, type ReactNode } from 'react'
import { HugeiconsIcon } from '@hugeicons/react'
import { InboxIcon } from '@hugeicons-pro/core-stroke-rounded'
import { Checkbox } from './Checkbox'
import { cx } from './cx'

// 没有类名时不输出空的 class 属性
const cn = (...names: Parameters<typeof cx>): string | undefined => cx(...names) || undefined
import { Empty } from './Empty'
import { Skeleton } from './Skeleton'
import { MenuFloatContext } from './Menu'
import css from './Table.module.css'

export type SortDir = 'asc' | 'desc'

export interface TableSort {
  key: string
  dir: SortDir
}

export interface TableColumn<T> {
  key: string
  header: ReactNode
  render: (row: T) => ReactNode
  /** CSS 宽度，如 '90px' 或 '20%'；不给则自适应 */
  width?: string
  align?: 'left' | 'right'
  /** 节点名、订单号、IP 这类要逐字核对的列 */
  mono?: boolean
  /** 可点表头排序 */
  sortable?: boolean
  /** ≤639 时整列隐藏（样稿 .h-m），把次要信息留给桌面 */
  hideOnMobile?: boolean
  /**
   * 列多的宽表在窄屏放不下时，把次要的列让出来（信息仍在详情里）：
   * narrow 在视口 ≤1699 时整列隐藏，tight 在 ≤1339 时整列隐藏（先让 narrow 的列，再让 tight 的列）
   */
  hideBelow?: 'tight' | 'narrow'
  /**
   * 长文本列（如「适用套餐」）：吃掉剩下的宽度，超出一行截断加省略号，被截断时悬停看全文（12-06）。
   * 表里有 fill 列时，别的列（数字、日期、状态、比例这类短值）不折行、按内容定宽，不再被长文本挤成两行
   */
  fill?: boolean
}

export interface TableProps<T> {
  columns: readonly TableColumn<T>[]
  rows: readonly T[]
  rowKey: (row: T) => Key
  /** 表格的无障碍名称，读屏用 */
  label: string
  loading?: boolean
  /** 空状态；不给则用默认一句 */
  empty?: ReactNode
  /** 行点击；传入则行可 Tab 聚焦，Enter / 空格触发同一回调 */
  onRowClick?: (row: T) => void
  /** 勾选：传入则第一列出现复选框 */
  selection?: {
    selected: ReadonlySet<Key>
    onChange: (next: Set<Key>) => void
  }
  /** 当前排序；配合列的 sortable */
  sort?: TableSort
  /** 点可排序的表头：同一列再点切换方向，换列时由调用方决定初始方向 */
  onSortChange?: (key: string) => void
  /** 表尾一行（样稿 .tfoot，48 高）：计数、分页按钮；内容自己用 flex 排，组件只给容器 */
  footer?: ReactNode
  /** 表头吸顶（表格放在自己滚动的容器里时用） */
  stickyHeader?: boolean
  /** 装进盒子（样稿 .box）：白底、1px 描边、圆角 12、溢出裁切；列表页一般都开 */
  boxed?: boolean
  /** 行里有弹出菜单时开：不裁切溢出（默认的横向滚动容器会把菜单切掉）；只在列放得下、不需要横向滚动的表上用 */
  overflowVisible?: boolean
  /** 用固定列宽布局：没写 width 的列吃掉剩余宽度，单元格里的不换行长串靠省略号收住，不再撑出页宽、不把别的列挤扁（用户列表这类首列是邮箱的表用） */
  fixedLayout?: boolean
  /** 给某一行加 className（如「当前选中」「已归档置灰」）；返回 undefined 不加 */
  rowClassName?: (row: T) => string | undefined
  /** 展开行：`keys` 里的行下面多一行占满整宽的细节（配合 `onRowClick` 切换）；行上带 aria-expanded */
  expanded?: {
    keys: ReadonlySet<Key>
    render: (row: T) => ReactNode
  }
}

/** fill 列被截断时，悬停用原生提示显示全文；没截断不出提示 */
function showFullWhenCut(e: MouseEvent<HTMLElement>) {
  const el = e.currentTarget
  el.title = el.scrollWidth > el.clientWidth ? (el.textContent ?? '') : ''
}

export function Table<T>({
  columns,
  rows,
  rowKey,
  label,
  loading = false,
  empty,
  onRowClick,
  selection,
  sort,
  onSortChange,
  footer,
  stickyHeader,
  boxed,
  overflowVisible,
  fixedLayout,
  rowClassName,
  expanded,
}: TableProps<T>) {
  const keys = rows.map(rowKey)
  const picked = selection ? keys.filter((k) => selection.selected.has(k)).length : 0
  const toggleAll = () => selection?.onChange(new Set(picked === keys.length ? [] : keys))
  const toggle = (key: Key) => {
    if (!selection) return
    const next = new Set(selection.selected)
    if (next.has(key)) next.delete(key)
    else next.add(key)
    selection.onChange(next)
  }
  const span = columns.length + (selection ? 1 : 0)

  // 容器会裁切（默认横向滚动、盒子）时，行里的菜单浮起来显示，不被切掉
  return (
    <MenuFloatContext.Provider value={!overflowVisible}>
    <div className={cn(css.root, boxed && css.boxed, overflowVisible && css.visible, footer != null && css.hasFooter)}>
      <div className={cn(css.scroll, overflowVisible && css.visible)}>
        <table className={cn(css.table, columns.some((c) => c.hideOnMobile) && css.fitMobile, fixedLayout && css.fixedLayout, columns.some((c) => c.fill) && css.hasFill)} aria-label={label} aria-busy={loading || undefined}>
          <colgroup>
            {selection && <col className={css.pickCol} />}
            {columns.map((c) => (
              <col key={c.key} className={cn(c.hideOnMobile && css.hideMobile, c.hideBelow && css[c.hideBelow === 'tight' ? 'hideTight' : 'hideNarrow'])} style={c.width ? { width: c.width } : undefined} />
            ))}
          </colgroup>
          <thead>
            <tr>
              {selection && (
                <th scope="col" className={cn(stickyHeader && css.sticky)}>
                  <Checkbox
                    small
                    aria-label="全选"
                    checked={keys.length > 0 && picked === keys.length}
                    indeterminate={picked > 0 && picked < keys.length}
                    disabled={keys.length === 0}
                    onChange={toggleAll}
                  />
                </th>
              )}
              {columns.map((c) => {
                const canSort = Boolean(c.sortable && onSortChange)
                const isSorted = canSort && sort?.key === c.key
                const ariaSort = canSort ? (isSorted ? (sort?.dir === 'asc' ? 'ascending' : 'descending') : 'none') : undefined

                return (
                  <th
                    key={c.key}
                    scope="col"
                    aria-sort={ariaSort}
                    className={cn(
                      c.align === 'right' && css.right,
                      c.hideOnMobile && css.hideMobile,
                      c.hideBelow && css[c.hideBelow === 'tight' ? 'hideTight' : 'hideNarrow'],
                      stickyHeader && css.sticky,
                      isSorted && css.sorted,
                    )}
                  >
                    {canSort ? (
                      <button
                        type="button"
                        className={cn(css.sortButton, c.align === 'right' && css.sortButtonRight)}
                        onClick={() => onSortChange!(c.key)}
                      >
                        <span>{c.header}</span>
                        <svg
                          viewBox="0 0 24 24"
                          width={12}
                          height={12}
                          stroke="currentColor"
                          strokeWidth={2}
                          fill="none"
                          aria-hidden="true"
                          className={cn(
                            css.sortIcon,
                            isSorted && css.sortIconActive,
                            isSorted && sort?.dir === 'desc' && css.sortIconDesc,
                          )}
                        >
                          <path d="m18 15-6-6-6 6" />
                        </svg>
                      </button>
                    ) : (
                      c.header
                    )}
                  </th>
                )
              })}
            </tr>
          </thead>
          <tbody>
            {loading &&
              [0, 1, 2].map((i) => (
                <tr key={`loading-${i}`}>
                  <td colSpan={span}>
                    <Skeleton height={14} width={`${70 - i * 15}%`} />
                  </td>
                </tr>
              ))}
            {!loading && rows.length === 0 && (
              <tr>
                <td colSpan={span} className={css.emptyCell}>
                  {empty ?? <Empty title="暂无数据" bare icon={<HugeiconsIcon icon={InboxIcon} size={20} strokeWidth={1.6} />} />}
                </td>
              </tr>
            )}
            {!loading &&
              rows.map((row, i) => {
                const key = keys[i]!
                const isPicked = selection?.selected.has(key) ?? false
                const isOpen = expanded?.keys.has(key) ?? false
                return (
                  <Fragment key={key}>
                    <tr
                      className={cn(isPicked && css.picked, onRowClick && css.clickable, isOpen && css.open, rowClassName?.(row))}
                      onClick={onRowClick ? () => onRowClick(row) : undefined}
                      tabIndex={onRowClick ? 0 : undefined}
                      aria-expanded={expanded ? isOpen : undefined}
                      onKeyDown={onRowClick ? (e) => activateOnKey(e, () => onRowClick(row)) : undefined}
                    >
                      {selection && (
                        <td onClick={(e) => e.stopPropagation()}>
                          <Checkbox small aria-label="选择此行" checked={isPicked} onChange={() => toggle(key)} />
                        </td>
                      )}
                      {columns.map((c) => (
                        <td key={c.key} className={cn(c.align === 'right' && css.right, c.mono && 'mono', c.hideOnMobile && css.hideMobile, c.hideBelow && css[c.hideBelow === 'tight' ? 'hideTight' : 'hideNarrow'], c.fill && css.fill)}>
                          {c.fill ? (
                            <span className={css.fillText} onMouseEnter={showFullWhenCut}>
                              {c.render(row)}
                            </span>
                          ) : (
                            c.render(row)
                          )}
                        </td>
                      ))}
                    </tr>
                    {isOpen && (
                      <tr className={css.detailRow}>
                        <td colSpan={span}>{expanded?.render(row)}</td>
                      </tr>
                    )}
                  </Fragment>
                )
              })}
          </tbody>
        </table>
      </div>
      {footer != null && <div className={css.footer}>{footer}</div>}
    </div>
    </MenuFloatContext.Provider>
  )
}

/** 行上的 Enter / 空格等同点击；只认行本身得到的按键，行里的链接、按钮、复选框各管各的 */
function activateOnKey(e: KeyboardEvent<HTMLTableRowElement>, activate: () => void) {
  if (e.target !== e.currentTarget || (e.key !== 'Enter' && e.key !== ' ')) return
  e.preventDefault()
  activate()
}
