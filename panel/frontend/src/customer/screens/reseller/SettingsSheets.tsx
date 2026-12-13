// 分销中心「设置」里的品牌名、TG 群链接、自定义线路弹层（从 index.tsx 拆出）

import { useState } from 'react'
import { Input, TextArea, useToast } from '../../../ui'
import { Btn, Sheet } from '../../kit'
import { useSetBrand, useSetCustomLines, useSetIntro, useSetTelegram } from './queries'
import { ABOUT_MAX, BRAND_MAX, CUSTOM_LINE_MAX, CUSTOM_LINES_MAX, INTRO_MAX, TG_MAX, customLinesBody } from './logic'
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

/** 固定 3 格，没填的格留空：比「加一行 / 删一行」少两个按钮，条数上限一眼就能看出来 */
function slots(lines: readonly string[]): string[] {
  return Array.from({ length: CUSTOM_LINES_MAX }, (_, i) => lines[i] ?? '')
}

export function CustomLinesSheet({ open, onClose, current }: { open: boolean; onClose: () => void; current: readonly string[] }) {
  const toast = useToast()
  const setLines = useSetCustomLines()
  const [values, setValues] = useState(() => slots(current))
  const [error, setError] = useState<string | null>(null)
  // 每次打开从当前值开始
  const [wasOpen, setWasOpen] = useState(open)
  if (open !== wasOpen) {
    setWasOpen(open)
    if (open) {
      setValues(slots(current))
      setError(null)
    }
  }

  function submit() {
    const lines = customLinesBody(values)
    setLines.mutate(lines, {
      onSuccess: () => {
        toast(lines.length ? '已保存，客户更新订阅后就能看到' : '已清空，客户的订阅里不再显示')
        onClose()
      },
      onError: (e) => setError((e as { fields?: Record<string, string> }).fields?.lines ?? (e.message || '没保存成，请稍后再试')),
    })
  }

  return (
    <Sheet
      open={open}
      onClose={onClose}
      title="自定义线路"
      dismissible={!setLines.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={onClose}>
            取消
          </Btn>
          <Btn busy={setLines.isPending} onClick={submit}>
            保存
          </Btn>
        </>
      }
    >
      <div className={css.form}>
        <p className={css.p}>客户订阅里会多出这几条线路，只显示名字、连不上，可以写官网、群组。</p>
        {values.map((v, i) => (
          <Input
            key={i}
            label={`第 ${i + 1} 条`}
            placeholder={i === 0 ? '如：官网 example.com' : undefined}
            hint={i === values.length - 1 ? `每条最多 ${CUSTOM_LINE_MAX} 字，留空的不显示` : undefined}
            value={v}
            maxLength={CUSTOM_LINE_MAX}
            onChange={(e) => setValues((old) => old.map((x, j) => (j === i ? e.target.value : x)))}
            error={i === 0 ? (error ?? undefined) : undefined}
          />
        ))}
      </div>
    </Sheet>
  )
}

/** 简介（导入页标题下一句）与介绍（导入页页底），只显示在自己卖出的订阅的导入页上 */
export function IntroSheet({ open, onClose, intro, about }: { open: boolean; onClose: () => void; intro: string; about: string }) {
  const toast = useToast()
  const setIntro = useSetIntro()
  const [introValue, setIntroValue] = useState(intro)
  const [aboutValue, setAboutValue] = useState(about)
  const [errors, setErrors] = useState<{ intro?: string; about?: string; form?: string }>({})
  const [wasOpen, setWasOpen] = useState(open)
  if (open !== wasOpen) {
    setWasOpen(open)
    if (open) {
      setIntroValue(intro)
      setAboutValue(about)
      setErrors({})
    }
  }

  function submit() {
    setIntro.mutate(
      { intro: introValue.trim(), about: aboutValue.trim() },
      {
        onSuccess: () => {
          toast('简介与介绍已保存')
          onClose()
        },
        onError: (e) => {
          const f = (e as { fields?: Record<string, string> }).fields
          setErrors(f && Object.keys(f).length > 0 ? { intro: f.intro, about: f.about } : { form: e.message || '没保存成，请稍后再试' })
        },
      },
    )
  }

  return (
    <Sheet
      open={open}
      onClose={onClose}
      title="简介与介绍"
      dismissible={!setIntro.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={onClose}>
            取消
          </Btn>
          <Btn busy={setIntro.isPending} onClick={submit}>
            保存
          </Btn>
        </>
      }
    >
      <div className={css.form}>
        <Input
          label="简介"
          hint={`订阅页标题下面一句，最多 ${INTRO_MAX} 字，留空不显示`}
          value={introValue}
          maxLength={INTRO_MAX}
          onChange={(e) => setIntroValue(e.target.value.replace(/[\r\n]/g, ''))}
          error={errors.intro}
        />
        <TextArea
          label="介绍"
          hint={`订阅页底部，最多 ${ABOUT_MAX} 字，可换行，留空不显示`}
          rows={6}
          value={aboutValue}
          maxLength={ABOUT_MAX}
          onChange={(e) => setAboutValue(e.target.value)}
          error={errors.about}
        />
        {errors.form && (
          <p className={css.error} role="alert">
            {errors.form}
          </p>
        )}
      </div>
    </Sheet>
  )
}
