import { requestRef } from '../../../core/error-ref'

/** 编号是排查线索，不证明账号身份、订阅生成或客户端收到了响应；尾号不能作匹配键。 */
export function requestCorrelation(id: string | null) {
  if (id === null) {
    return { full: null, short: '无请求编号', detail: '未记录请求编号，不能按请求关联', title: '没有请求编号；同一账号或来源也可能有多次请求。' }
  }
  // 错误页的排障编号还接受 nginx 的 32 位串；业务留证只认带连字符的 UUID。
  const suffix = id.length === 36 ? requestRef(id) : null
  if (!suffix) {
    return { full: null, short: '请求编号不可用', detail: '请求编号格式不符，不能按请求关联', title: '这条记录没有可用于核对的请求编号。' }
  }
  return { full: id, short: `请求 …${suffix}`, detail: `请求编号 ${id}`, title: '列表显示末 8 位，尾号相同不代表同一次请求。请展开核对完整编号。' }
}
