import { z } from 'zod'

// 站点级 DoH 密钥（订阅下发页「DoH 密钥」卡）：形状照 panel/internal/module/subscription/handler/doh_keys.go，
// 无 omitempty 的字段必填，revoked_at / last_used_at 是指针（nullable）。

export const dohKeySchema = z.object({
  id: z.string(),
  label: z.string(),
  hint: z.string(),
  limit_per_hour: z.number(),
  active: z.boolean(),
  note: z.string(),
  created_at: z.string(),
  revoked_at: z.string().nullable(),
  last_used_at: z.string().nullable(),
})
export type DohKey = z.output<typeof dohKeySchema>

export const dohKeyListSchema = z.object({
  items: z.array(dohKeySchema),
  limit: z.object({ default: z.number(), max: z.number() }),
})
export type DohKeyList = z.output<typeof dohKeyListSchema>

/** 新建结果：明文令牌与链接只在这一次响应里出现 */
export const dohKeyCreatedSchema = z.object({
  key: dohKeySchema,
  token: z.string(),
  url: z.string(),
  backups: z.array(z.string()),
})
export type DohKeyCreated = z.output<typeof dohKeyCreatedSchema>

/** 吊销回 204，没有响应体 */
export const dohKeyRevoked = z.undefined()

// 与 Go service/doh_keys.go 的 normalizeDoHKeyInput 同一口径（按字符数，不是字节数）
export const LABEL_MAX = 40
export const NOTE_MAX = 200

export interface DohKeyFormInput {
  label: string
  note: string
  /** 输入框原文；留空 = 用缺省值 */
  limit: string
}

export interface DohKeyBody {
  label: string
  note: string
  limit_per_hour: number
}

export type DohKeyFormResult = { ok: true; body: DohKeyBody } | { ok: false; fields: Partial<Record<'label' | 'note' | 'limit_per_hour', string>> }

/** 本地校验，文案与后端逐字相同；editing 时标签不参与（标签建好后不能改） */
export function checkDohKeyForm(input: DohKeyFormInput, max: number, editing = false): DohKeyFormResult {
  const label = input.label.trim()
  const note = input.note.trim()
  const fields: Partial<Record<'label' | 'note' | 'limit_per_hour', string>> = {}
  if (!editing && (label === '' || [...label].length > LABEL_MAX)) fields.label = `名称必填，最多 ${LABEL_MAX} 个字`
  if ([...note].length > NOTE_MAX) fields.note = `备注最多 ${NOTE_MAX} 个字`
  const text = input.limit.trim()
  // 留空交给后端取缺省（0 = 缺省）
  let limit = 0
  if (text !== '') {
    limit = /^\d+$/.test(text) ? Number(text) : -1
    if (limit < 1 || limit > max) fields.limit_per_hour = `每小时上限必须是 1–${max} 的整数`
  }
  if (Object.keys(fields).length > 0) return { ok: false, fields }
  return { ok: true, body: { label, note, limit_per_hour: limit } }
}

const pad = (n: number) => String(n).padStart(2, '0')

/** 「最近使用」列：从没被用过写「从未使用」，否则本地时间到分钟 */
export function lastUsedText(iso: string | null): string {
  if (iso === null) return '从未使用'
  const d = new Date(iso)
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

/** 密钥提示尾巴：库里只存末 4 位，展示成 …xxxx 供辨认 */
export const hintText = (hint: string) => `…${hint}`
