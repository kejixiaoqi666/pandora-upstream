import { href } from '../../../core/router'
import { Callout } from '../../kit'
import { modulePath } from '../../modules'
import { requiredLeft } from '../setup/logic'
import { useSetupChecklist } from '../setup/queries'

// 仪表盘顶部的一行提示：清单里还有没做完的必做 / 建议项时出现，指向「上线清单」；读不到或都做完了就不画。
export function SetupHint() {
  const { data } = useSetupChecklist()
  if (!data) return null
  const left = data.total - data.done
  if (left <= 0) return null
  const required = requiredLeft(data)
  return (
    <Callout action={<a href={href(modulePath('system', 'setup'))}>去看看</a>}>
      上线清单还有 {left} 项没配好{required > 0 ? `，其中 ${required} 项是必做` : ''}。
    </Callout>
  )
}
