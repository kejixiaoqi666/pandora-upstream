import type { AppName } from '../common/apps'
import type { Device } from '../common/clients'
import type { GuideText } from '../common/app-update'
import vergeTimes from './videos/clash-verge.json'
import vergeVideo from './videos/clash-verge.mp4'
import vergePoster from './videos/clash-verge.webp'
import flclashTimes from './videos/flclash.json'
import flclashVideo from './videos/flclash.mp4'
import flclashPoster from './videos/flclash.webp'
import nextinTimes from './videos/nextin.json'
import nextinVideo from './videos/nextin.mp4'
import nextinPoster from './videos/nextin.webp'

// ---------------------------------------------------------------------------
// 帮助中心内置的 App 教程（#/help?tutorial=<代号>）：每个平台只做首推的一个 App。画面是照真 App 还原的界面录成的一段完整
// 操作（dev/tutorial/，npm run tutorial:record 重录到 help/videos/），步骤跟着视频走。每步的起点取自一起录出来的 json，
// 名字对应 dev/tutorial/<代号>.js 里的 chapter。画面已经演了一遍，文字只留照着点的那几下（xiaobai 12-25：文字太多，只留关键的）。
//
// App 自己的按钮名、页面名照它的简体中文界面原样写，登记成 { button }（用户 10-08 定的例外，禁用词守卫
// tests/mock-customer-wording.test.ts 只放行本文件和 common/app-update.ts 里 button 的值）。出处（12-25 核过）：
// - FlClash v0.9.5：官方 Linux 包在手机宽度下整个走过一遍，长按菜单拿它的源码在安卓触摸下跑过，系统授权框看源码。停在这一版：
//   0.9.6 起换了新写的内核，用户反馈还不稳（xiaobai 12-25 定）。第一次打开要把一段声明一字不差抄进去；这时收到的一键
//   添加链接会留着，过完声明才弹确认框
// - Clash Verge Rev v2.6.0：官方 Linux 包整个走过一遍。一键添加不弹确认框，在「首 页」添加好并提示，约 3 秒内自己跳到「订 阅」页；原来有别的时不会自动
//   换过去，要点一下新卡片（源码 src-tauri/src/utils/resolve/scheme.rs）
// - 星拓 Nextin 1.4：不开源、只有 App Store 版，没在真机上走过。界面照官方文档 wiki.nextinnet.com 的截图，首次连接的隐私说明与
//   系统授权照第三方教程的真机截图；一键添加后会不会再问一次，官方只说「核对 App 展示的来源再导入」，没有画面
// 下载地址、发布页与图标和「添加到 App」、订阅导入页共用一份：screens/common/apps.ts 的 APPS。
// ---------------------------------------------------------------------------

export const TUTORIAL_PARAM = 'tutorial'

export type TutorialId = 'flclash' | 'clash-verge' | 'nextin'

export interface VideoStep {
  /** 在视频里从第几秒开始 */
  at: number
  title: string
  text: GuideText
}

export interface TutorialVideo {
  src: string
  poster: string
  /** 画面尺寸：手机竖着，电脑横着 */
  width: number
  height: number
  /** 秒 */
  duration: number
}

export interface Tutorial {
  id: TutorialId
  /** apps.ts 的 APPS 里的名字 */
  app: AppName
  /** 页面上叫它什么（Clash Verge Rev 在导入页叫 Clash Verge） */
  name: string
  /** 目录里的一行 */
  label: string
  /** 下载按钮按这几个系统给 */
  devices: readonly Device[]
  intro: string
  /** 下载区下面的一句：哪里下、装不上怎么办 */
  installNote: string
  video: TutorialVideo
  steps: readonly VideoStep[]
}

/** 录制时一起写进 json 的画面尺寸与时长 */
const frame = ({ width, height, duration }: { width: number; height: number; duration: number }) => ({ width, height, duration })

const FLCLASH: Tutorial = {
  id: 'flclash',
  app: 'FlClash',
  name: 'FlClash',
  label: '安卓 · FlClash',
  devices: ['android'],
  intro: '安卓首推，免费开源',
  installNote: '老手机装不上，到发布页下 armv7 版',
  video: { src: flclashVideo, poster: flclashPoster, ...frame(flclashTimes) },
  steps: [
    {
      at: flclashTimes.steps.import,
      title: '一键添加',
      text: ['装好后，在「我的套餐」点', { button: '添加到 App' }, '，再点 FlClash 的', { button: '添加' }],
    },
    {
      at: flclashTimes.steps.agree,
      title: '第一次打开，过声明',
      text: ['点', { button: '同意' }, '，长按那段话', { button: '全选' }, '、', { button: '复制' }, '，再', { button: '粘贴' }, '到下面的框'],
    },
    {
      at: flclashTimes.steps.confirm,
      title: '确认添加',
      text: ['弹出', { button: '添加配置' }, '，点', { button: '确定' }],
    },
    {
      at: flclashTimes.steps.node,
      title: '选线路',
      text: ['在', { button: '代理' }, '里点闪电测速，选数字小的'],
    },
    {
      at: flclashTimes.steps.start,
      title: '启动',
      text: ['在', { button: '仪表盘' }, '点蓝色圆钮，弹窗点', { button: '允许' }, '、', { button: '确定' }],
    },
  ],
}

const CLASH_VERGE: Tutorial = {
  id: 'clash-verge',
  app: 'Clash Verge',
  name: 'Clash Verge Rev',
  label: '电脑 · Clash Verge Rev',
  devices: ['windows', 'mac'],
  intro: 'Windows 和 Mac 首推，免费开源',
  installNote: 'Mac 提示无法验证开发者：到「系统设置 → 隐私与安全性」点「仍要打开」',
  video: { src: vergeVideo, poster: vergePoster, ...frame(vergeTimes) },
  steps: [
    {
      at: vergeTimes.steps.import,
      title: '一键添加',
      text: ['装好后，在「我的套餐」点', { button: '添加到 App' }, '，再点 Clash Verge 的', { button: '添加' }, '，浏览器问就点', { button: '打开' }],
    },
    {
      at: vergeTimes.steps.confirm,
      title: '等它添加好',
      text: ['看到', { button: '导入订阅成功' }, '就行。以前添加过别的，点一下新的那张卡片'],
    },
    {
      at: vergeTimes.steps.node,
      title: '选线路',
      text: ['在', { button: '代 理' }, '里展开第一组，点', { button: '延迟测试' }, '图标，选数字小的'],
    },
    {
      at: vergeTimes.steps.start,
      title: '打开系统代理',
      text: ['回', { button: '首 页' }, '，打开', { button: '系统代理' }],
    },
  ],
}

const NEXTIN: Tutorial = {
  id: 'nextin',
  app: '星拓 Nextin',
  name: '星拓 Nextin',
  label: '苹果 · 星拓 Nextin',
  devices: ['ios'],
  intro: 'iPhone 和 iPad 首推，免费',
  installNote: '国区 App Store 搜不到，要用外区（如美区）Apple ID 下载',
  video: { src: nextinVideo, poster: nextinPoster, ...frame(nextinTimes) },
  steps: [
    {
      at: nextinTimes.steps.import,
      title: '一键添加',
      text: ['装好后，在「我的套餐」点', { button: '添加到 App' }, '，再点星拓的', { button: '添加' }, '，弹窗点', { button: '打开' }, '。星拓里再问就确认'],
    },
    {
      at: nextinTimes.steps.node,
      title: '选线路',
      text: ['点', { button: '选择节点' }, '，展开第一组，点右上角闪电测速，选数字小的'],
    },
    {
      at: nextinTimes.steps.start,
      title: '连接',
      text: ['回首页点中间的圆钮，弹窗依次点', { button: '继续' }, '、', { button: '允许' }, '，再输锁屏密码'],
    },
  ],
}

export const TUTORIALS: readonly Tutorial[] = [FLCLASH, CLASH_VERGE, NEXTIN]

/** 每个设备首推的那一篇 */
export const tutorialFor = (device: Device): Tutorial => (device === 'android' ? FLCLASH : device === 'ios' ? NEXTIN : CLASH_VERGE)

/** 教程卡的大标题 */
export const tutorialTitle = (t: Tutorial): string => `${t.name} 使用教程`

/** 搜索时比的文字：页面上看得到的标题、说明与每一步 */
export function tutorialText(t: Tutorial): string {
  const steps = t.steps.flatMap((s) => [s.title, typeof s.text === 'string' ? s.text : s.text.map((p) => (typeof p === 'string' ? p : p.button)).join('')])
  return [t.label, tutorialTitle(t), t.intro, t.installNote, ...steps].join('\n')
}

/** 地址里的代号；不认识的返回 null（当作没指定） */
export const parseTutorial = (raw: string | null): Tutorial | null => TUTORIALS.find((t) => t.id === raw) ?? null
