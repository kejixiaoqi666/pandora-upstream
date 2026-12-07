/** 浏览器的 localStorage；没有 window（node 里的测试）或被禁用（隐私模式、站点数据被拦）时为 null */
export function browserStorage(): Storage | null {
  if (typeof window === 'undefined') return null
  try {
    return window.localStorage
  } catch {
    return null
  }
}
