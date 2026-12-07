// 新口令的本地预检：与后端 identity 的 validatePassword（panel/internal/module/identity/service/password.go）同一套规则、
// 同样的先后与文案，后端仍是最终裁判。两边对同一张用例表 password-cases.json 跑测试，规则改了两边一起改。
// 字符按 Unicode 码点数（不是 UTF-16 长度），字母、数字按 Unicode 类别（\p{L}、\p{Nd} 对应 Go 的 unicode.IsLetter、IsDigit），
// 所以中文、全角数字都算；上限按 UTF-8 字节数。

const MIN_CHARS = 8
const STAFF_MIN_CHARS = 12
const MAX_BYTES = 256

/** 有问题返回给用户看的一句话，没问题返回 null。staff：后台人员（管理员）的口令至少 12 个字符 */
export function passwordProblem(password: string, staff = false): string | null {
  const chars = [...password].length
  if (chars < MIN_CHARS) return '密码至少需要 8 个字符'
  if (new TextEncoder().encode(password).length > MAX_BYTES) return '密码过长'
  if (password.includes('\0')) return '密码含有不支持的字符'
  if (!/\p{L}/u.test(password) || !/\p{Nd}/u.test(password)) return '密码必须同时包含字母和数字'
  if (staff && chars < STAFF_MIN_CHARS) return '管理员密码至少需要 12 个字符'
  return null
}
