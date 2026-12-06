import { useState, type ReactNode } from 'react'
import { Button, HoldButton, Modal } from '../ui'
import { batchSummary, runBatch, type BatchResult, type RunBatchOptions } from './batch'
import css from './BatchRunModal.module.css'

type Phase = { k: 'confirm' } | { k: 'running'; done: number; total: number } | { k: 'done'; res: BatchResult }

export interface BatchRunModalProps<T> {
  title: string
  /** 动词:通过 / 记录打款 / 转入余额……用在长按键和汇总里 */
  verb: string
  /** 选中的全部条目 */
  rows: readonly T[]
  /** 确认阶段顶部的一句话:处理多少条、合计多少钱 */
  summary: ReactNode
  /** 可选:共享表单(统一的处理原因、打款流水号) */
  children?: ReactNode
  /** 表单校验未过时为 false,长按键禁用 */
  canConfirm?: boolean
  batch: Pick<RunBatchOptions<T>, 'id' | 'label' | 'run' | 'describe'>
  /** 关闭:processed 为是否真的处理过;failedIds 是仍失败、要留在勾选里的 */
  onClose: (result: { processed: boolean; failedIds: string[] }) => void
  /** 每批跑完刷新列表查询 */
  onSettled: () => void
}

export function BatchRunModal<T>({ title, verb, rows, summary, children, canConfirm = true, batch, onClose, onSettled }: BatchRunModalProps<T>) {
  // 调用方按 session 挂载(`{batch && <BatchRunModal key=… />}`),所以每次打开都是新实例,初始就是确认阶段
  const [phase, setPhase] = useState<Phase>({ k: 'confirm' })
  const [work, setWork] = useState<readonly T[]>(rows)

  const start = async (items: readonly T[]) => {
    if (items.length === 0) return
    setWork(items)
    setPhase({ k: 'running', done: 0, total: items.length })
    const res = await runBatch(items, {
      ...batch,
      onProgress: (done, total) => setPhase({ k: 'running', done, total }),
    })
    onSettled()
    setPhase({ k: 'done', res })
  }

  const running = phase.k === 'running'
  const sum = phase.k === 'done' ? batchSummary(verb, phase.res) : null
  const failedRows = phase.k === 'done' ? work.filter((r) => phase.res.failed.some((f) => f.id === batch.id(r))) : []

  const close = () => {
    if (phase.k === 'done') onClose({ processed: true, failedIds: phase.res.failed.map((f) => f.id) })
    else onClose({ processed: false, failedIds: [] })
  }

  const actions =
    phase.k === 'confirm' ? (
      <>
        <Button size="dialog" onClick={close}>
          取消
        </Button>
        {/* 动钱、撤不回:长按确认(xiaobai 12-06 定) */}
        <HoldButton size="dialog" variant="danger" disabled={rows.length === 0 || !canConfirm} onConfirm={() => void start(rows)}>
          {`按住${verb} ${rows.length} 条`}
        </HoldButton>
      </>
    ) : phase.k === 'done' ? (
      <>
        <Button size="dialog" variant="primary" onClick={close}>
          完成
        </Button>
        {failedRows.length > 0 && (
          <Button size="dialog" onClick={() => void start(failedRows)}>
            重试失败的 {failedRows.length} 条
          </Button>
        )}
      </>
    ) : undefined

  return (
    <Modal open onClose={close} dismissible={!running} title={title} actions={actions}>
      {phase.k === 'confirm' && (
        <div className={css.body}>
          <p className={css.summary}>{summary}</p>
          {children}
        </div>
      )}

      {phase.k === 'running' && (
        <div className={css.body} aria-live="polite">
          <p className={css.progressText}>
            处理中 {phase.done} / {phase.total}
          </p>
          <div className={css.track}>
            <div className={css.fill} style={{ width: `${phase.total ? Math.round((phase.done / phase.total) * 100) : 0}%` }} />
          </div>
          <p className={css.hint}>逐条处理,请不要关闭页面。</p>
        </div>
      )}

      {phase.k === 'done' && sum && (
        <div className={css.body} aria-live="polite">
          <p className={sum.tone === 'danger' ? css.resultBad : css.resultOk}>{sum.text}</p>
          {phase.res.failed.length > 0 && (
            <ul className={css.failed}>
              {phase.res.failed.map((f) => (
                <li key={f.id}>
                  <b>{f.label}</b>
                  <span>{f.message}</span>
                </li>
              ))}
            </ul>
          )}
          {phase.res.failed.length > 0 && <p className={css.hint}>失败的仍留在勾选里,点「重试失败的」只重发这几条。</p>}
        </div>
      )}
    </Modal>
  )
}
