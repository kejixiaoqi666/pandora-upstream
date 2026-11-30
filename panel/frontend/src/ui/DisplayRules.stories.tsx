import type { Meta, StoryObj } from '@storybook/react-vite'
import type { ReactNode } from 'react'
import { Button } from './Button'
import { cx } from './cx'
import css from './DisplayRules.module.css'
import { Region } from './Region'
import { Status } from './Status'
import { Table, type TableColumn } from './Table'
import { Tag } from './Tag'
import { Truncate } from './Truncate'
import { Bytes, EmptyValue, Money, Percent, Time } from './Values'

// ---------------------------------------------------------------------------
// 显示规范（规划第 9 节）：每条规则一组正例与反例并排。正例用 ui/ 的组件和 core/format.ts，
// 反例是故意手写的错误样子（截图里见过的、页面里自己拼的）。为什么这样定写在 docs/style/display.md（D3）。
// 假数据只用保留地址与 example 域名。
// ---------------------------------------------------------------------------

const meta = {
  title: '显示规范/正例与反例',
  parameters: { layout: 'padded' },
  tags: ['!autodocs'],
} satisfies Meta

export default meta
type Story = StoryObj<typeof meta>

const NOW = new Date(2026, 10, 30, 14, 5, 0)
const minutesAgo = (m: number) => new Date(NOW.getTime() - m * 60_000)

function Rule({ good, bad, goodWhy, badWhy, stacked = false }: { good: ReactNode; bad: ReactNode; goodWhy: ReactNode; badWhy: ReactNode; stacked?: boolean }) {
  return (
    <div className={cx(css.rule, stacked && css.stacked)}>
      <section className={cx(css.side, css.good)} aria-label="正例">
        <div className={css.verdict}>✓ 这样写</div>
        {good}
        <div className={css.why}>{goodWhy}</div>
      </section>
      <section className={cx(css.side, css.bad)} aria-label="反例">
        <div className={css.verdict}>✗ 不要这样</div>
        {bad}
        <div className={css.why}>{badWhy}</div>
      </section>
    </div>
  )
}

const Rows = ({ children }: { children: ReactNode }) => <ul className={css.rows}>{children}</ul>

export const 地区: Story = {
  render: () => (
    <Rule
      good={
        <Rows>
          <li><Region code="MY" city="吉隆坡" /></li>
          <li><Region code="HK" city="葵涌" /></li>
          <li><Region code="TW" city="台北" /></li>
          <li><Region code="US" city="洛杉矶" /></li>
          <li><Region code={null} /></li>
        </Rows>
      }
      goodWhy="旗 + 两位代码 + 中文简称；城市与英文全称在悬停提示里；台湾不放旗、留同宽空位；识别不出写「—」，不放旗。"
      bad={
        <Rows>
          <li><span className={css.cell}>MY</span></li>
          <li><span className={css.cell}>Hong Kong, Kwai Tsing District</span></li>
          <li><Truncate text="United States California Los Angeles" className={css.cell} /></li>
          <li><span className={css.cell}>未知</span></li>
        </Rows>
      }
      badWhy="有的只有代码、有的是英文全称被截成省略号、未知写成文字：同一列各是各的样子。"
    />
  ),
}

export const 名称: Story = {
  render: () => (
    <Rule
      good={
        <Rows>
          <li>东京-IIJ-01</li>
          <li>香港-HKT-02</li>
          <li className={css.mono}>tokyo-iij-01</li>
        </Rows>
      }
      goodWhy="人填的名称去首尾空白、合并连续空格，建议写成「地区-线路-序号」；日志和接口里用系统生成的小写短横线代码（等宽）。"
      bad={
        <Rows>
          <li>{'  Tokyo_IIJ  01 '}</li>
          <li>HK｜hkt·2</li>
          <li>香港02(新)</li>
        </Rows>
      }
      badWhy="中英文、大小写、分隔符混用，多余空格不清掉。"
    />
  ),
}

export const 节点标签: Story = {
  render: () => (
    <Rule
      good={
        <Rows>
          <li><span className={css.chip}>东京-IIJ-01 · VLESS <Tag tone="neutral">标准版</Tag></span></li>
          <li><span className={css.chip}>香港-HKT-02 · Hysteria2 <Tag tone="neutral">专业版</Tag></span></li>
        </Rows>
      }
      goodWhy="固定「名称 · 协议」；档位或权限组是单独的标签，不拼进文字。协议写法只有一份（VLESS、Hysteria2、Mieru…）。"
      bad={
        <Rows>
          <li>标准版 | 东京-IIJ-01 · vless</li>
          <li>香港-HKT-02 · hy2</li>
        </Rows>
      }
      badWhy="有的带「档位 |」前缀、有的没有；协议大小写和简称不统一。"
    />
  ),
}

export const 数字: Story = {
  render: () => (
    <Rule
      good={
        <Rows>
          <li><span>用户</span><span className={css.plainNum}>12,408</span></li>
          <li><span>在线设备</span><span className={css.plainNum}>   903</span></li>
          <li><span>订单</span><span className={css.plainNum}>1,240,551</span></li>
        </Rows>
      }
      goodWhy="千分位（formatCount）；数字列右对齐、等宽数字，位数一眼能比。"
      bad={
        <Rows>
          <li><span>用户</span><span>12408</span></li>
          <li><span>在线设备</span><span>903.0</span></li>
          <li><span>订单</span><span>1.24M</span></li>
        </Rows>
      }
      badWhy="没有千分位、计数带小数、换成英文缩写。"
    />
  ),
}

export const 百分比: Story = {
  render: () => (
    <Rule
      good={
        <Rows>
          <li><span>流量已用</span><Percent ratio={0.4249} /></li>
          <li><span>丢包</span><Percent ratio={0.004} /></li>
          <li><span>CPU</span><Percent ratio={0} /></li>
          <li><span>到达率</span><Percent ratio={null} /></li>
        </Rows>
      }
      goodWhy="取整；大于 0 小于 1% 写「<1%」；没有数据写「—」。"
      bad={
        <Rows>
          <li><span>流量已用</span><span>42.49%</span></li>
          <li><span>丢包</span><span>0.0%</span></li>
          <li><span>到达率</span><span>0%</span></li>
        </Rows>
      }
      badWhy="小数位不一；有丢包却显示 0.0%；拿 0 充当没有数据。"
    />
  ),
}

export const 容量与流量: Story = {
  render: () => (
    <Rule
      good={
        <Rows>
          <li><span>本期已用</span><Bytes value={148_000_000_000} /></li>
          <li><span>总流量</span><Bytes value="20450000000000" /></li>
          <li><span>小文件</span><Bytes value={512} /></li>
        </Rows>
      }
      goodWhy="1024 进位、MB / GB / TB、最多三位有效数字，数字和单位之间一个空格；速率另写 Mbps。"
      bad={
        <Rows>
          <li><span>本期已用</span><span>148000000000 B</span></li>
          <li><span>总流量</span><span>20.45TB</span></li>
          <li><span>小文件</span><span>0.0005MB</span></li>
        </Rows>
      }
      badWhy="不换单位、按 1000 进位、单位前不空格、位数过多。"
    />
  ),
}

export const 时间: Story = {
  render: () => (
    <Rule
      good={
        <Rows>
          <li><span>最后心跳</span><Time at={minutesAgo(3)} now={NOW} /></li>
          <li><span>上次登录</span><Time at={new Date(2026, 10, 29, 9, 12)} now={NOW} /></li>
          <li><span>创建</span><Time at={new Date(2026, 9, 3, 8, 30)} now={NOW} /></li>
          <li><span>订阅</span><Time at={new Date(2027, 0, 7, 0, 0)} now={NOW} variant="expiry" /></li>
        </Rows>
      }
      goodWhy="7 天内用相对时间，更早用绝对时间；悬停总能看到带时区的完整时间；到期写「38 天后到期」。"
      bad={
        <Rows>
          <li><span>最后心跳</span><span>2026-11-30T06:02:00Z</span></li>
          <li><span>上次登录</span><span>11/29/2026, 9:12:00 AM</span></li>
          <li><span>订阅</span><span>剩余 37.4 天</span></li>
        </Rows>
      }
      badWhy="直接吐 ISO 串或浏览器默认格式，到期写成小数天数。"
    />
  ),
}

export const 金额: Story = {
  render: () => (
    <Rule
      good={
        <Rows>
          <li><span>实付</span><Money minor={89900} /></li>
          <li><span>退款</span><Money minor={-4120} /></li>
          <li><span>余额</span><Money minor={123456789} /></li>
        </Rows>
      }
      goodWhy="「¥」加两位小数、千分位，负数用负号；右对齐、等宽数字。"
      bad={
        <Rows>
          <li><span>实付</span><span>899元</span></li>
          <li><span>退款</span><span>(¥41.2)</span></li>
          <li><span>余额</span><span>¥1234567.89</span></li>
        </Rows>
      }
      badWhy="单位写法不一、负数用括号、小数位不足、没有千分位。"
    />
  ),
}

export const 空值: Story = {
  render: () => (
    <Rule
      good={
        <Rows>
          <li><span>备注</span><EmptyValue /></li>
          <li><span>到期</span><Time at={null} /></li>
          <li><span>流量</span><Bytes value={null} /></li>
        </Rows>
      }
      goodWhy="一律「—」，读屏读作「无」。格式化函数遇到空值统一返回它。"
      bad={
        <Rows>
          <li><span>备注</span><span>N/A</span></li>
          <li><span>到期</span><span>null</span></li>
          <li><span>流量</span><span>0 B</span></li>
        </Rows>
      }
      badWhy="「-」「无」「N/A」「null」混用；拿 0 充当未知。"
    />
  ),
}

export const 截断与悬停: Story = {
  render: () => (
    <Rule
      good={
        <Rows>
          <li><span>订阅令牌</span><Truncate middle mono text="a3f9c2d17e8b4f0a9c6d2e1b7f3a8c4d" /></li>
          <li><span>备注</span><Truncate text="这台机器在机房迁移名单里，月底前换到新机柜，换完记得改接入地址" className={css.cell} /></li>
          <li><span>金额</span><Money minor={1289900} /></li>
        </Rows>
      }
      goodWhy="单行省略；ID、哈希从中间截；悬停和键盘聚焦都能看到全文。数字、金额、状态不截。"
      bad={
        <Rows>
          <li><span>订阅令牌</span><span className={css.mono}>a3f9c2d17e8b4f0a…</span></li>
          <li><span>备注</span><span>这台机器在机房迁移名单里，月底前换到新机柜，换完记得改接入地址</span></li>
          <li><span>金额</span><span>¥12,89…</span></li>
        </Rows>
      }
      badWhy="ID 截掉尾巴分不清；长文字撑高行；金额被截。"
    />
  ),
}

export const 状态: Story = {
  render: () => (
    <Rule
      good={
        <Rows>
          <li><Status tone="ok">在线</Status></li>
          <li><Status tone="warn">证书 7 天后过期</Status></li>
          <li><Status tone="danger">离线</Status></li>
          <li><Status tone="off">未接入</Status></li>
          <li><Status tone="progress">升级中</Status></li>
        </Rows>
      }
      goodWhy="圆点 + 文字，颜色固定对应：正常绿、提醒黄、故障红、未接入或已下线灰、进行中蓝。"
      bad={
        <Rows>
          <li><span>●</span></li>
          <li><Status tone="ok">离线</Status></li>
          <li><span>状态：2</span></li>
        </Rows>
      }
      badWhy="只靠颜色；颜色和含义对不上；直接显示状态码。"
    />
  ),
}

interface ServerRow {
  id: string
  name: string
  region: string | null
  status: 'ok' | 'warn' | 'danger' | 'off'
  ip: string
  version: string
  note?: string
}

const SERVERS: readonly ServerRow[] = [
  { id: 's1', name: '东京-IIJ-01', region: 'JP', status: 'ok', ip: '203.0.113.14', version: '2026.11.2' },
  { id: 's2', name: '香港-HKT-02', region: 'HK', status: 'warn', ip: '198.51.100.42', version: '2026.10.4', note: '节点端落后两个版本' },
  { id: 's3', name: '吉隆坡-AIMS-01', region: 'MY', status: 'off', ip: '2001:db8::1f', version: '2026.11.2', note: '已接入但还没有节点' },
  { id: 's4', name: '台北-HiNet-01', region: 'TW', status: 'danger', ip: '192.0.2.8', version: '2026.11.2' },
]
const STATUS_TEXT = { ok: '在线', warn: '可升级', danger: '离线', off: '未接入' } as const

const goodColumns: TableColumn<ServerRow>[] = [
  { key: 'name', header: '名称', render: (r) => <Truncate text={r.name} /> },
  { key: 'region', header: '地区', width: '150px', render: (r) => <Region code={r.region} /> },
  { key: 'ip', header: '地址', width: '150px', mono: true, render: (r) => r.ip },
  { key: 'status', header: '状态', width: '110px', render: (r) => <Status tone={r.status}>{STATUS_TEXT[r.status]}</Status> },
  {
    key: 'op',
    header: '操作',
    width: '150px',
    align: 'right',
    render: (r) => (
      <span className={css.chip}>
        {r.status === 'off' ? <Button size="xs">新建节点</Button> : <span className={css.slot} aria-hidden="true">新建节点</span>}
        <Button size="xs" variant="link">详情</Button>
      </span>
    ),
  },
]

const badColumns: TableColumn<ServerRow>[] = [
  {
    key: 'name',
    header: '名称',
    render: (r) => (
      <div>
        {r.name}
        {r.note && <div className={css.inlineNote}>{r.note}，请尽快处理，否则可能影响用户使用</div>}
      </div>
    ),
  },
  { key: 'region', header: '地区', render: (r) => (r.region === 'MY' ? 'Malaysia Kuala Lumpur' : r.region ?? '') },
  { key: 'ver', header: '版本', render: (r) => `v${r.version} · 经 gRPC` },
  { key: 'op', header: '操作', render: (r) => (r.status === 'off' ? <Button size="xs">新建节点</Button> : <Button size="xs" variant="link">详情</Button>) },
]

export const 行高与操作列: Story = {
  render: () => (
    <Rule
      stacked
      good={<Table label="服务器（正例）" columns={goodColumns} rows={SERVERS} rowKey={(r) => r.id} boxed />}
      goodWhy="行高由密度决定，不因提示变高；操作列固定宽度靠右，「至多一个主操作 · 详情 · 更多」，主操作不适用时留空位，各行对齐。"
      bad={<Table label="服务器（反例）" columns={badColumns} rows={SERVERS} rowKey={(r) => r.id} boxed />}
      badWhy="提示整句写在行里把行撑高；「新建节点」只在部分行出现，操作列对不齐；每行重复版本号和「经 gRPC」。"
    />
  ),
}

export const 提示放哪: Story = {
  render: () => (
    <Rule
      good={
        <Rows>
          <li><Status tone="warn">可升级</Status><span className={css.why}>悬停或详情里看原因</span></li>
          <li><span className={css.why}>很多行同一个问题：表格上方一条可关的提示「3 台服务器已接入但还没有节点」，带「筛出来」</span></li>
        </Rows>
      }
      goodWhy="行里只放状态和一个提醒；原因在悬停与详情里；批量的问题放表格上方的提示条；字段说明在字段下，页面说明在「?」帮助。"
      bad={
        <Rows>
          <li><span className={css.inlineNote}>该服务器节点端版本较旧，建议尽快升级到最新版本以获得更好的稳定性</span></li>
        </Rows>
      }
      badWhy="整句提示写在行里。"
    />
  ),
}

export const 重复的固定信息: Story = {
  render: () => (
    <Rule
      good={
        <Rows>
          <li><span>东京-IIJ-01</span><span /></li>
          <li><span>香港-HKT-02</span><Status tone="warn">可升级</Status></li>
          <li><span>吉隆坡-AIMS-01</span><span className={css.why}>经备用通道</span></li>
        </Rows>
      }
      goodWhy="每行都一样的东西不逐行显示：版本只在落后时写「可升级」，通道只在不是默认方式时写。"
      bad={
        <Rows>
          <li><span>东京-IIJ-01</span><span>v2026.11.2 · 经 gRPC</span></li>
          <li><span>香港-HKT-02</span><span>v2026.10.4 · 经 gRPC</span></li>
          <li><span>吉隆坡-AIMS-01</span><span>v2026.11.2 · 经 gRPC</span></li>
        </Rows>
      }
      badWhy="每行重复同一个版本号和通道，真正不一样的那一行反而看不出来。"
    />
  ),
}

export const IP与域名: Story = {
  render: () => (
    <Rule
      good={
        <Rows>
          <li className={css.mono}>203.0.113.14</li>
          <li className={css.mono}>2001:db8::1f</li>
          <li className={css.mono}>sub.example.com</li>
        </Rows>
      }
      goodWhy="等宽字体，逐字可核对。文档、Storybook、假后端里只用保留地址和 example 域名（tests/reserved-addresses.test.ts 扫描）。"
      bad={
        <Rows>
          <li>203.0.113.14</li>
          <li>2001:DB8:0:0:0:0:0:1F</li>
        </Rows>
      }
      badWhy="比例字体里 0、O、1、l 难分；IPv6 不压缩、大小写不统一。"
    />
  ),
}
