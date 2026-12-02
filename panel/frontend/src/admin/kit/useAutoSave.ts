import { useEffect, useState, useSyncExternalStore, type ChangeEvent, type KeyboardEvent } from 'react'
import { AutoSaver, type AutoSaveDeps } from './autosave'

const STATUS_PENDING = '保存中…'
const STATUS_DONE = '已保存'

/**
 * 后台简单设置「改完即存」：输入框失焦或按 Enter 存，Esc 还原；开关、下拉选中即存。
 * 逻辑在 `autosave.ts`（见那里的说明），这里只接 React 与控件属性。
 * 要重新认证的敏感项（域名、密钥、涉钱）不用它，保留保存按钮。
 */
export function useAutoSave<F extends object, B>(deps: AutoSaveDeps<F, B>) {
  const [saver] = useState(() => new AutoSaver<F, B>(deps))
  // 每次渲染后换上最新的 deps（事件处理在渲染之后触发，拿到的总是最新的）
  useEffect(() => saver.setDeps(deps))
  const snap = useSyncExternalStore(saver.subscribe, saver.getSnapshot)
  const form: F = { ...deps.saved(), ...snap.draft }
  const statusOf = (key: keyof F): string | undefined => (snap.pending.has(key) ? STATUS_PENDING : snap.done.has(key) ? STATUS_DONE : undefined)

  return {
    form,
    errors: snap.errors,
    statusOf,
    isBusy: (key: keyof F) => snap.pending.has(key),
    /** 还有没存下去的内容（保存中，或校验没过留着的输入）：发送测试这类要用已保存配置的操作据此禁用 */
    dirty: snap.pending.size > 0 || Object.keys(snap.draft).length > 0,
    /** 文本框 / 文本域：失焦存，Enter（单行）存，Esc 还原；errorKey 是请求里的字段名（缺省同 key） */
    text: (key: keyof F & string, errorKey: string = key) => ({
      value: form[key] as string,
      disabled: snap.pending.has(key),
      error: snap.errors[errorKey],
      status: statusOf(key),
      onChange: (e: ChangeEvent<HTMLInputElement | HTMLTextAreaElement>) => {
        saver.clearError(errorKey)
        saver.edit({ [key]: e.target.value } as Partial<F>)
      },
      onBlur: () => void saver.commit([key]),
      onKeyDown: (e: KeyboardEvent<HTMLInputElement | HTMLTextAreaElement>) => {
        if (e.key === 'Escape') {
          saver.revert([key])
          e.currentTarget.blur()
        } else if (e.key === 'Enter' && e.currentTarget.tagName === 'INPUT') {
          e.currentTarget.blur()
        }
      },
    }),
    /** 开关（ui 的 Switch，事件式 onChange）：选中即存 */
    toggle: (key: keyof F & string) => ({
      checked: form[key] as boolean,
      disabled: snap.pending.has(key),
      onChange: (e: ChangeEvent<HTMLInputElement>) => void saver.commit([key], { [key]: e.target.checked } as Partial<F>),
    }),
    /** 设置行里的开关（kit 的 SettingRow，布尔式 onChange）：选中即存 */
    row: (key: keyof F & string) => ({
      checked: form[key] as boolean,
      disabled: snap.pending.has(key),
      onChange: (v: boolean) => void saver.commit([key], { [key]: v } as Partial<F>),
    }),
    /** 下拉：选中即存 */
    pick: (key: keyof F & string, errorKey: string = key) => ({
      value: form[key] as string,
      disabled: snap.pending.has(key),
      error: snap.errors[errorKey],
      status: statusOf(key),
      onChange: (e: { target: { value: string } }) => void saver.commit([key], { [key]: e.target.value } as Partial<F>),
    }),
    /** 其它控件（单选卡片等）自行改值后即存 */
    commit: (keys: (keyof F)[], patch?: Partial<F>) => saver.commit(keys, patch),
  }
}
