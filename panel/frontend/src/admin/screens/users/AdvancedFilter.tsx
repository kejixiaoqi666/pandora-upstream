import { useState } from 'react'
import { Button, Checkbox, Input, Select, Tag } from '../../../ui'
import { usePlanOptions } from './queries'
import { cleanAdv, isYmd, type AdvChip, type AdvKey, type AdvState } from './user-filter'
import css from './AdvancedFilter.module.css'

type Patch = Partial<Record<AdvKey, string | undefined>>

/** 「不限 / 是 / 否」三态下拉的选项：值 1 = 是，0 = 否，空 = 不限 */
function triOptions(yes: string, no: string) {
  return [
    { value: '1', label: yes },
    { value: '0', label: no },
  ]
}

/**
 * 输入框：输入时只改本地草稿，失焦或按 Enter 才回写（免得每敲一个字发一次请求）。
 * 地址被外部改了（前进后退、点掉已选条件）草稿跟着地址走；填的内容不合规就标红、不回写。
 */
function DraftInput({
  label,
  value,
  onCommit,
  disabled,
  type = 'text',
  placeholder,
  normalize,
}: {
  label: string
  value: string
  onCommit: (v: string) => void
  disabled?: boolean
  /** decimal 是金额这类带小数的数字：按文本收、弹数字键盘 */
  type?: 'text' | 'date' | 'number' | 'decimal'
  placeholder?: string
  /** 把草稿规整成要回写的值；返回 undefined 表示不合规 */
  normalize: (draft: string) => string | undefined
}) {
  const [draft, setDraft] = useState(value)
  const [seen, setSeen] = useState(value)
  if (value !== seen) {
    setSeen(value)
    setDraft(value)
  }
  const normalized = draft.trim() === '' ? '' : normalize(draft)
  const invalid = normalized === undefined
  const commit = () => {
    if (invalid) {
      setDraft(value)
      return
    }
    if (normalized !== value) onCommit(normalized)
  }
  return (
    <Input
      size="sm"
      label={label}
      type={type === 'decimal' ? 'text' : type}
      value={draft}
      disabled={disabled}
      placeholder={placeholder}
      error={invalid ? '格式不对' : undefined}
      min={type === 'number' ? 1 : undefined}
      max={type === 'number' ? 1_000_000 : undefined}
      inputMode={type === 'number' ? 'numeric' : type === 'decimal' ? 'decimal' : undefined}
      onChange={(e) => {
        const v = e.target.value
        setDraft(v)
        // 日期框选满一个合法日期就生效；其余等失焦或 Enter
        if (type === 'date' && isYmd(v)) onCommit(v)
      }}
      onBlur={commit}
      onKeyDown={(e) => {
        if (e.key === 'Enter') commit()
      }}
    />
  )
}

/** 用户列表的高级筛选面板：身份类条件。每一项改了就回写地址（互相矛盾的组合由 patchAdv 化解） */
export function AdvancedFilterPanel({ adv, onPatch, onClear }: { adv: AdvState; onPatch: (p: Patch) => void; onClear: () => void }) {
  const plans = usePlanOptions()
  const text = (key: AdvKey) => (raw: string) => cleanAdv(key, raw)
  const tri = (key: 'ev' | 'hr' | 'hn' | 'tr', label: string, yes: string, no: string) => (
    <Select
      size="sm"
      label={label}
      emptyOption="不限"
      options={triOptions(yes, no)}
      value={adv[key] ?? ''}
      onChange={(e) => onPatch({ [key]: e.target.value || undefined })}
    />
  )
  return (
    <section className={css.panel} aria-label="高级筛选">
      <div className={css.grid}>
        {tri('ev', '邮箱验证', '已验证', '未验证')}
        <DraftInput label="邮箱域名" value={adv.ed ?? ''} placeholder="如 gmail.com" normalize={text('ed')} onCommit={(v) => onPatch({ ed: v })} />

        <DraftInput label="注册日期 · 从" type="date" value={adv.cf ?? ''} normalize={text('cf')} onCommit={(v) => onPatch({ cf: v })} />
        <DraftInput label="注册日期 · 到（含当天）" type="date" value={adv.ct ?? ''} normalize={text('ct')} onCommit={(v) => onPatch({ ct: v })} />

        <DraftInput label="最近登录 · 从" type="date" value={adv.lf ?? ''} disabled={!!adv.nl} normalize={text('lf')} onCommit={(v) => onPatch({ lf: v })} />
        <DraftInput label="最近登录 · 到（含当天）" type="date" value={adv.lt ?? ''} disabled={!!adv.nl} normalize={text('lt')} onCommit={(v) => onPatch({ lt: v })} />
        <div className={css.check}>
          <Checkbox
            label="只看从没登录过的"
            checked={!!adv.nl}
            onChange={(e) => onPatch({ nl: e.target.checked ? '1' : undefined })}
          />
        </div>

        {tri('hr', '邀请人', '有邀请人', '没有邀请人')}
        <DraftInput
          label="邀请人邮箱或 ID"
          value={adv.rf ?? ''}
          disabled={adv.hr === '0'}
          placeholder="邮箱片段，或完整用户 ID"
          normalize={text('rf')}
          onCommit={(v) => onPatch({ rf: v })}
        />
        <DraftInput
          label="邀请人数不少于"
          type="number"
          value={adv.im ?? ''}
          placeholder="如 3"
          normalize={text('im')}
          onCommit={(v) => onPatch({ im: v })}
        />

        {tri('hn', '后台备注', '有备注', '没有备注')}
        <DraftInput
          label="备注包含"
          value={adv.nt ?? ''}
          disabled={adv.hn === '0'}
          placeholder="备注里的文字"
          normalize={text('nt')}
          onCommit={(v) => onPatch({ nt: v })}
        />

        <Select
          size="sm"
          label="当前套餐"
          emptyOption="不限"
          options={(plans.data ?? []).map((p) => ({ value: p.id, label: p.status === 'draft' ? `${p.name}（草稿）` : p.name }))}
          value={adv.pl ?? ''}
          onChange={(e) => onPatch({ pl: e.target.value || undefined })}
        />
        {tri('tr', '注册试用', '领过试用', '没领过试用')}
        <DraftInput label="套餐到期 · 从" type="date" value={adv.ef ?? ''} normalize={text('ef')} onCommit={(v) => onPatch({ ef: v })} />
        <DraftInput label="套餐到期 · 到（含当天）" type="date" value={adv.et ?? ''} normalize={text('et')} onCommit={(v) => onPatch({ et: v })} />

        <DraftInput label="余额不少于（元）" type="decimal" value={adv.bn ?? ''} placeholder="如 10" normalize={text('bn')} onCommit={(v) => onPatch({ bn: v })} />
        <DraftInput label="余额不多于（元）" type="decimal" value={adv.bx ?? ''} placeholder="如 100.50" normalize={text('bx')} onCommit={(v) => onPatch({ bx: v })} />

        <DraftInput label="累计付款不少于（元）" type="decimal" value={adv.pn ?? ''} placeholder="如 100" normalize={text('pn')} onCommit={(v) => onPatch({ pn: v })} />
        <DraftInput label="累计付款不多于（元）" type="decimal" value={adv.px ?? ''} placeholder="如 1000" normalize={text('px')} onCommit={(v) => onPatch({ px: v })} />

        <DraftInput label="已用流量不少于（GB）" type="decimal" value={adv.un ?? ''} placeholder="如 10" normalize={text('un')} onCommit={(v) => onPatch({ un: v })} />
        <DraftInput label="已用流量不多于（GB）" type="decimal" value={adv.ux ?? ''} placeholder="如 500.5" normalize={text('ux')} onCommit={(v) => onPatch({ ux: v })} />
        <DraftInput label="已用占上限不少于（%）" type="number" value={adv.up ?? ''} placeholder="如 80" normalize={text('up')} onCommit={(v) => onPatch({ up: v })} />
      </div>
      <div className={css.foot}>
        <Button variant="text" size="sm" onClick={onClear} disabled={Object.keys(adv).length === 0}>
          清除高级筛选
        </Button>
      </div>
    </section>
  )
}

/** 已选条件：一个条件一枚，点 × 去掉；高级筛选收起时也看得见当前筛着什么 */
export function AdvancedChips({ chips, onRemove, onClear }: { chips: AdvChip[]; onRemove: (c: AdvChip) => void; onClear: () => void }) {
  if (chips.length === 0) return null
  return (
    <div className={css.chips} role="group" aria-label="已选的筛选条件">
      {chips.map((c) => (
        <Tag key={c.id} tone="outline" className={css.chip}>
          {c.label}
          <button type="button" className={css.chipX} aria-label={`去掉：${c.label}`} onClick={() => onRemove(c)}>
            ×
          </button>
        </Tag>
      ))}
      <Button variant="text" size="sm" onClick={onClear}>
        清除全部
      </Button>
    </div>
  )
}
