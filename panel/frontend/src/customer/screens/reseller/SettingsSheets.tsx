// 分销中心「设置」里的品牌名、TG 群链接弹层（从 index.tsx 拆出）

import { useState } from 'react'
import { Input, useToast } from '../../../ui'
import { Btn, Sheet } from '../../kit'
import { useSetBrand, useSetTelegram } from './queries'
import { BRAND_MAX, TG_MAX } from './logic'
import css from './Reseller.module.css'

export function BrandSheet({ open, onClose, current }: { open: boolean; onClose: () => void; current: string }) {
  const toast = useToast()
  const setBrand = useSetBrand()
  const [value, setValue] = useState(current)
  const [error, setError] = useState<string | null>(null)
  // 每次打开从当前值开始
  const [wasOpen, setWasOpen] = useState(open)
  if (open !== wasOpen) {
    setWasOpen(open)
    if (open) {
      setValue(current)
      setError(null)
    }
  }

  function submit() {
    setBrand.mutate(value.trim(), {
      onSuccess: () => {
        toast(value.trim() ? '品牌名已保存' : '已改回用套餐名')
        onClose()
      },
      onError: (e) => setError((e as { fields?: Record<string, string> }).fields?.brand_name ?? (e.message || '没保存成，请稍后再试')),
    })
  }

  return (
    <Sheet
      open={open}
      onClose={onClose}
      title="品牌名"
      dismissible={!setBrand.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={onClose}>
            取消
          </Btn>
          <Btn busy={setBrand.isPending} onClick={submit}>
            保存
          </Btn>
        </>
      }
    >
      <div className={css.form}>
        <Input
          label="客户 App 里显示的名字"
          hint={`最多 ${BRAND_MAX} 字，留空用套餐名`}
          value={value}
          maxLength={BRAND_MAX}
          onChange={(e) => setValue(e.target.value)}
          error={error ?? undefined}
        />
      </div>
    </Sheet>
  )
}

export function TelegramSheet({ open, onClose, current }: { open: boolean; onClose: () => void; current: string }) {
  const toast = useToast()
  const setTelegram = useSetTelegram()
  const [value, setValue] = useState(current)
  const [error, setError] = useState<string | null>(null)
  // 每次打开从当前值开始
  const [wasOpen, setWasOpen] = useState(open)
  if (open !== wasOpen) {
    setWasOpen(open)
    if (open) {
      setValue(current)
      setError(null)
    }
  }

  function submit() {
    setTelegram.mutate(value.trim(), {
      onSuccess: () => {
        toast(value.trim() ? 'TG 群链接已保存' : '已清空，客户不再看到加群')
        onClose()
      },
      onError: (e) => setError((e as { fields?: Record<string, string> }).fields?.telegram_url ?? (e.message || '没保存成，请稍后再试')),
    })
  }

  return (
    <Sheet
      open={open}
      onClose={onClose}
      title="TG 群"
      dismissible={!setTelegram.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={onClose}>
            取消
          </Btn>
          <Btn busy={setTelegram.isPending} onClick={submit}>
            保存
          </Btn>
        </>
      }
    >
      <div className={css.form}>
        <Input
          label="群链接"
          placeholder="https://t.me/你的群"
          hint="不用绑机器人，留空就不显示"
          inputMode="url"
          value={value}
          maxLength={TG_MAX}
          onChange={(e) => setValue(e.target.value)}
          error={error ?? undefined}
        />
      </div>
    </Sheet>
  )
}
