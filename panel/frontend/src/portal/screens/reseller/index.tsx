import { QueryView } from '../../../ui'
import { useResellerMe } from './api'
import { Apply } from './Apply'
import { Center } from './Center'

// 分销中心（#/reseller）：还不是分销商时是申请页（审核中 / 被驳回 / 填申请），是分销商时是管理页。
export default function Reseller() {
  const me = useResellerMe()
  return (
    <QueryView query={me} rows={4} isEmpty={() => false} empty={null}>
      {(m) => (m.status === '' ? <Apply me={m} /> : <Center me={m} />)}
    </QueryView>
  )
}
