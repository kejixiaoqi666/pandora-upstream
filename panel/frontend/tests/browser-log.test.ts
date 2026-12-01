import { describe, expect, it } from 'vitest'
import { formatBrowserLine } from '../dev/browser-log'

describe('browser log line', () => {
  it('is one greppable line tagged [browser] with the app and page', () => {
    const line = formatBrowserLine('admin', { level: 'error', msg: 'boom\nat foo', path: '/#/plans' }, new Date('2026-12-01T00:00:00Z'))
    expect(line).toBe('2026-12-01T00:00:00.000Z [browser] admin error /#/plans boom ⏎ at foo\n')
  })

  it('caps huge messages and tolerates a non-string payload', () => {
    const line = formatBrowserLine('customer', { msg: 'x'.repeat(10_000) })
    expect(line.length).toBeLessThan(4200)
    expect(line).toContain('[browser] customer log ')
    expect(formatBrowserLine('customer', { msg: 42 })).toContain(' 42\n')
  })
})
