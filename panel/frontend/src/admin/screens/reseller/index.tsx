import type { AdminScreenProps } from '../index'
import { Applications } from './Applications'
import { Resellers } from './Resellers'
import { SettingsTab } from './SettingsTab'

// 后台「分销」：申请审核 /reseller/applications?status=、分销商 /reseller/resellers?status=、分销设置 /reseller/settings。
export default function ResellerScreen({ tab }: AdminScreenProps) {
  if (tab === 'resellers') return <Resellers />
  if (tab === 'settings') return <SettingsTab />
  return <Applications />
}
