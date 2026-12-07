import { describe, expect, it } from 'vitest'
import cases from './password-cases.json'
import { passwordProblem } from './password'

// 同一张表也由 Go 的 identity/service 的 TestValidatePasswordMatchesFrontendCases 读：两边对每一条给出同样的结论和文案
describe('passwordProblem follows the backend password rule', () => {
  it.each(cases)('$password (staff=$staff) → $want', ({ password, staff, want }) => {
    expect(passwordProblem(password, staff)).toBe(want)
  })
})
