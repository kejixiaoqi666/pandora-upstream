import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import ts from 'typescript'
import { describe, expect, it } from 'vitest'

// ---------------------------------------------------------------------------
// 设置说明规则（12-06，.agents/rules/design-spec-admin.md 第 10 节）：开关说明 ≤ 30 字、输入框提示 ≤ 20 字，
// 都只写一句；范围、缺省、格式、原理不写（交给控件、单位后缀与后端报错），风险进确认框。
// 字数 = 去掉空白后的字符数；属性值里的每个字符串 / 模板字面量各算一条（三元两支分开算）。
// 同口径的统计脚本见 PR 说明；这里只守上限。
// ---------------------------------------------------------------------------

const ADMIN = new URL('../src/admin/', import.meta.url).pathname
const LIMITS: Record<string, { prop: string; max: number }[]> = {
  SettingRow: [{ prop: 'description', max: 30 }],
  Input: [{ prop: 'hint', max: 20 }],
  TextArea: [{ prop: 'hint', max: 20 }],
  NumberField: [{ prop: 'hint', max: 20 }],
  Select: [{ prop: 'hint', max: 20 }],
  DomainEditor: [{ prop: 'hint', max: 20 }],
}

function walk(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) return walk(p)
    return name.endsWith('.tsx') && !/\.(test|stories)\.tsx$/.test(name) ? [p] : []
  })
}

const len = (s: string) => [...s.replace(/\s/g, '')].length

/** 一个属性值里的全部字面量（字符串、无替换模板、带替换模板的静态部分） */
function literals(node: ts.Node, out: string[] = []): string[] {
  if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) out.push(node.text)
  else if (ts.isTemplateExpression(node)) out.push(node.head.text + node.templateSpans.map((s) => s.literal.text).join(''))
  else if (ts.isJsxExpression(node) || ts.isConditionalExpression(node) || ts.isParenthesizedExpression(node) || ts.isBinaryExpression(node)) ts.forEachChild(node, (c) => void literals(c, out))
  return out
}

function overLimit(file: string): string[] {
  const src = ts.createSourceFile(file, readFileSync(file, 'utf8'), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
  const out: string[] = []
  const visit = (node: ts.Node) => {
    if (ts.isJsxSelfClosingElement(node) || ts.isJsxOpeningElement(node)) {
      const rules = LIMITS[node.tagName.getText(src)]
      for (const attr of node.attributes.properties) {
        if (!ts.isJsxAttribute(attr) || !attr.initializer) continue
        const rule = rules?.find((r) => r.prop === attr.name.getText(src))
        if (!rule) continue
        for (const text of literals(attr.initializer)) {
          if (len(text) > rule.max) {
            const line = src.getLineAndCharacterOfPosition(attr.getStart(src)).line + 1
            out.push(`${relative(ADMIN, file)}:${line} ${rule.prop} ${len(text)} 字 > ${rule.max}：${text}`)
          }
        }
      }
    }
    ts.forEachChild(node, visit)
  }
  visit(src)
  return out
}

describe('admin settings copy stays short', () => {
  it('switch descriptions ≤ 30 and field hints ≤ 20 characters', () => {
    expect(walk(ADMIN).flatMap(overLimit)).toEqual([])
  })

  it('the check catches a long hint', () => {
    const probe = join(ADMIN, '__probe__.tsx')
    const src = ts.createSourceFile(probe, '<Input hint={x ? "短" : "一二三四五六七八九十一二三四五六七八九十一"} />', ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
    const hits: number[] = []
    const visit = (n: ts.Node) => {
      if (ts.isJsxSelfClosingElement(n)) for (const a of n.attributes.properties) if (ts.isJsxAttribute(a) && a.initializer) hits.push(...literals(a.initializer).map(len))
      ts.forEachChild(n, visit)
    }
    visit(src)
    expect(hits).toEqual([1, 21])
  })
})
