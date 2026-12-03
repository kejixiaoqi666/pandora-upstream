import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { formatCount } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { Button, Card, Segmented, StatStrip } from '../../../ui'
import { IpLink } from '../../kit'
import { simulateResponse } from './behaviorSchemas'
import { reasonLabel, settingsBody, settingsProblems, type SettingsForm } from './logic'
import { useFailure } from './queries'
import css from './guard.module.css'

const DAYS = [
  { value: '3', label: '3 天' },
  { value: '7', label: '7 天' },
  { value: '14', label: '14 天' },
]

/** 配置模拟：用表单里还没保存的设置，重放最近的订阅拉取，看会处置多少。切到拦截或收紧阈值之前先看一眼 */
export function SimulateCard({ form }: { form: SettingsForm }) {
  const api = useApi()
  const fail = useFailure()
  const [days, setDays] = useState('7')
  const run = useMutation({
    mutationFn: () => api.post('v1/guard/simulate', simulateResponse, { body: { ...settingsBody(form, ''), days: Number(days) } }),
    onError: (e) => fail(e),
  })
  const invalid = Object.keys(settingsProblems(form)).length > 0
  const r = run.data
  return (
    <Card
      title="配置模拟"
      subtitle="按上面表单里的数（不用先保存）重放最近的订阅拉取，只看结果、不改任何东西"
      extra={<Segmented label="重放天数" size="sm" options={DAYS} value={days} onChange={setDays} />}
      footer={
        <Button variant="primary" busy={run.isPending} disabled={invalid} onClick={() => run.mutate()}>
          开始模拟
        </Button>
      }
    >
      <div className={css.settingBlock}>
        <p className={css.faint}>每分钟上限按日志时间在内存里数，和线上的限流略有出入；令牌名单不参与重放。结果是估计，用来比较松紧，不是精确数字。</p>
        {invalid && <p className={css.faint}>表单里有填错的地方，先改好才能模拟。</p>}
        {r && (
          <>
            <StatStrip
              label="模拟结果"
              count={4}
              items={[
                { label: '重放请求', value: formatCount(r.rows) },
                { label: '会被拦', value: formatCount(r.would_block) },
                { label: '会给假订阅', value: formatCount(r.would_honeypot) },
                { label: '涉及账号', value: formatCount(r.accounts) },
              ]}
            />
            {r.truncated && <p className={css.faint}>日志太多，只重放了最近的一部分。</p>}
            <p className={css.faint}>放行 {formatCount(r.pass)}，只观察 {formatCount(r.observe)}，被处置的来源 {formatCount(r.ips)} 个。</p>
            {r.by_reason.length > 0 && <p className={css.faint}>原因：{r.by_reason.map((b) => `${reasonLabel(b.reason)} ${formatCount(b.count)}`).join('；')}</p>}
            {r.top.length > 0 && (
              <ul className={css.hitList}>
                {r.top.slice(0, 10).map((s) => (
                  <li key={s.ip}>
                    <span className={css.mono}><IpLink ip={s.ip} /></span> · {formatCount(s.count)} 次 · {reasonLabel(s.reason)}
                    {s.accounts > 0 ? ` · ${s.accounts} 个账号` : ''}
                  </li>
                ))}
              </ul>
            )}
          </>
        )}
      </div>
    </Card>
  )
}
