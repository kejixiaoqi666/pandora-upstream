import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { z } from 'zod'
import { useApi } from '../../../shell/runtime'
import { Drawer, Segmented } from '../../../ui'
import css from './UsageDrawer.module.css'
import type { Item } from './api'

const digest = z.object({ online: z.number().nullable(), limit: z.number().nullable(), first_use: z.string().nullable(), last_pull: z.string().nullable(), today: z.string(), days: z.array(z.object({ day: z.string(), count: z.number(), first: z.string(), last: z.string() })) })
const clock = new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' })
const stamp = new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', dateStyle: 'short', timeStyle: 'short' })
export function UsageDrawer({ item, onClose }: {item:Item; onClose:()=>void}) {
 const api=useApi(); const [range,setRange]=useState('7')
 const q=useQuery({queryKey:['portal','reseller','usage',item.id],queryFn:({signal})=>api.get(`v1/me/reseller/subscriptions/${item.id}/usage`,digest,{signal})})
 const d=q.data
 const cutoff=d ? new Date(Date.parse(d.today+'T00:00:00Z')-(Number(range)-1)*86400000).toISOString().slice(0,10) : ''
 const days=d?.days.filter(x=>x.day>=cutoff)??[]
 return <div className={css.usage}><Drawer open onClose={onClose} title={item.label||item.plan_name} subtitle="使用摘要 · 北京时间">
 {q.isError ? <p role="alert">读取失败。<button onClick={()=>void q.refetch()}>重试</button></p> : !d ? <p>正在读取…</p> : <><p>在线设备：<b>{d.online??'暂无数据'} / {d.limit||'不限'}</b></p><p>首次激活：{d.first_use?stamp.format(new Date(d.first_use)):item.state==='pending'?'未激活':'暂无记录'}<br/>最近成功拉取：{d.last_pull?stamp.format(new Date(d.last_pull)):'暂无记录'}</p><Segmented label="拉取记录范围" value={range} onChange={setRange} options={[{value:'1',label:'今天'},{value:'7',label:'7 天'},{value:'30',label:'30 天'}]}/><p>已记录成功拉取 {days.reduce((sum,x)=>sum+x.count,0)} 次</p>{days.length ? <table><thead><tr><th>日期</th><th>次数</th><th>首次</th><th>末次</th></tr></thead><tbody>{days.map(x=><tr key={x.day}><td>{x.day}</td><td>{x.count}</td><td>{clock.format(new Date(x.first))}</td><td>{clock.format(new Date(x.last))}</td></tr>)}</tbody></table>:<p>此期间暂无成功拉取记录</p>}</>}
 </Drawer></div>
}
