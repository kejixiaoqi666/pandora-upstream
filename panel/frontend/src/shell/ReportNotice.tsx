import { useEffect } from 'react'
import { reportNotice } from './crash-report'

/** 放在走不下去的提示旁边：显示出来时报一次「用户碰壁」（说明见 crash-report.ts 的 reportNotice）；本身不渲染任何东西 */
export function ReportNotice({ kind }: { kind: string }) {
  useEffect(() => reportNotice(kind), [kind])
  return null
}
