// 分销商自定义线路的规整与校验，用户端与后台两个假后端共用；口径照 Go reseller 的 customLines：
// 每条去掉首尾空白、空的丢掉；最多 3 条、每条 30 字、不许控制字符、不许重复。

/** 合法回规整后的线路；不合法回中文原因（null 表示类型都不对，按 400 处理） */
export function customLinesCheck(raw: unknown): { lines: string[] } | { problem: string } | null {
  if (!Array.isArray(raw) || raw.some((x) => typeof x !== 'string')) return null
  const lines = (raw as string[]).map((x) => x.trim()).filter((x) => x !== '')
  if (lines.length > 3) return { problem: '最多 3 条' }
  // eslint-disable-next-line no-control-regex
  if (lines.some((l) => [...l].length > 30 || /[\u0000-\u001f\u007f-\u009f]/.test(l))) return { problem: '每条最多 30 个字' }
  if (new Set(lines).size !== lines.length) return { problem: '有两条一样' }
  return { lines }
}
