/** 与 Go render.UAFamily 同序。只返回家族，不把原始 UA 当未知值显示。 */
const families: ReadonlyArray<readonly [string, readonly string[]]> = [
  ['sing-box', ['sing-box', 'sfi/', 'sfa/']], ['shadowrocket', ['shadowrocket']],
  ['stash', ['stash']], ['loon', ['loon']], ['surfboard', ['surfboard']],
  ['clash', ['clash', 'mihomo']], ['quantumult', ['quantumult']], ['surge', ['surge']],
  ['v2ray', ['v2ray']], ['shadowsocks', ['shadowsocks']],
]

export function uaFamily(ua: string): string {
  const lower = ua.toLowerCase()
  if (!lower) return 'none'
  return families.find(([, needles]) => needles.some((n) => lower.includes(n)))?.[0] ?? 'other'
}
