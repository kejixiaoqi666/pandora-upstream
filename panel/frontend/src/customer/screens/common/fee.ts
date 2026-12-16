import { formatMoney } from '../../../core/format'
import { isChain, type PaymentMethod } from './catalog'

/** 应付低于该方式最低额时的单行提示 */
export function minLine(m: Pick<PaymentMethod, 'min_amount'>): string {
  return `这个付款方式最低 ${formatMoney(m.min_amount, 'CNY')}`
}

/** 交易所另收的提现费不是付款通道收的费用。 */
export function usdtTransferNote(m: Pick<PaymentMethod, 'method'>): string | null {
  if (!isChain(m)) return null
  return '交易所提币手续费另付：到账数量要和收银台一致，少了就认不出这笔付款。'
}
