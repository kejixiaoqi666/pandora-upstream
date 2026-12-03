// 国旗 SVG 雪碧图的生成器：把 country-flag-icons（MIT）的 3x2 旗帜合成一个 <symbol> 雪碧图，
// 写到 src/ui/flags/sprite.svg，由 ui/Region.tsx 以 ?url 引用（独立的带哈希资源，不进 JS 与 CSS）。
// 台湾（TW）不收（用户 11-30 定），香港、澳门收区旗。
// 升级 country-flag-icons 后运行：node tests/flag-sprite.ts --write ；tests/flag-sprite.test.ts 核对产物与这里一致。
import { readdirSync, readFileSync, writeFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

export const EXCLUDED = new Set(['TW'])

const sourceDir = fileURLToPath(new URL('../node_modules/country-flag-icons/3x2/', import.meta.url))
export const spritePath = fileURLToPath(new URL('../src/ui/flags/sprite.svg', import.meta.url))

export function buildFlagSprite(): string {
  const files = readdirSync(sourceDir)
    .filter((f) => /^[A-Z]{2}\.svg$/.test(f))
    .sort()
  const symbols = files.flatMap((file) => {
    const code = file.slice(0, 2)
    if (EXCLUDED.has(code)) return []
    const svg = readFileSync(sourceDir + file, 'utf8').trim()
    const open = /^<svg\b[^>]*>/.exec(svg)
    if (!open || !svg.endsWith('</svg>')) throw new Error(`${file}: unexpected SVG shape`)
    const viewBox = /viewBox="([^"]+)"/.exec(open[0])?.[1]
    if (!viewBox) throw new Error(`${file}: missing viewBox`)
    // 雪碧图里所有旗共用一个文档：源文件不能带 id，否则 <use> 引用会串
    const body = svg.slice(open[0].length, -'</svg>'.length)
    if (/\bid=/.test(body)) throw new Error(`${file}: contains id attributes`)
    // XML 注释里不许出现 --，带了整份雪碧图解析失败、所有旗都画不出
    if (body.includes('<!--')) throw new Error(`${file}: contains comments`)
    return [`<symbol id="${code}" viewBox="${viewBox}">${body}</symbol>`]
  })
  return `<svg xmlns="http://www.w3.org/2000/svg"><!-- country-flag-icons (MIT) 生成，勿手改：npm run flags -->\n${symbols.join('\n')}\n</svg>\n`
}

if (process.argv.includes('--write')) writeFileSync(spritePath, buildFlagSprite())
