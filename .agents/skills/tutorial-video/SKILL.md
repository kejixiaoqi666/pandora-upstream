---
name: tutorial-video
description: pandora 帮助中心里 App 教程视频的制作：在 orb 里断网跑真 App 逐屏对照，用 HTML 还原界面，录成整段操作的视频，抽帧检查，给 xiaobai 预览。用户说「做个教程」「加一篇 XX 的教程」「教程换成 XX」「重录视频」「教程画面不对」「App 改版了」时使用。只改教程旁边的几句文字，直接改 tutorials.ts，不用走这里。
---

# App 教程视频

教程页长什么样、文字写多少、每个平台教哪个 App，规矩在 `.agents/rules/screens-customer-support.md` 的「上手教程」一条，先读它。这里只写怎么做出来。以下命令都在仓库根跑，`S` 指脚本目录：

```bash
S=.agents/skills/tutorial-video/scripts
```

## 1. 跑真 App，逐屏截图

画面只画亲眼见过的。凭源码文案猜过一次，画出了 App 里不存在的按钮，还漏了首次打开的声明。

版本用 `panel/frontend/src/customer/screens/common/apps.ts` 里让用户下载的那一版；用户说「App 改版了」也对这一版，不跟新版（要换版本先问 xiaobai）。官方 Linux 包从它的 Release 下。有的发布页没有 SHA256SUMS，Release 资产的 `digest` 就是官方 SHA256，对上再装：

```bash
R=clash-verge-rev/clash-verge-rev T=v2.6.0 F=Clash.Verge_2.6.0_amd64.deb   # FlClash：concord-net/FlClash v0.9.5 FlClash-0.9.5-linux-amd64.deb，另有 FlClash-0.9.5-SHA256SUMS 可 sha256sum -c
gh release download $T -R $R -p "$F" -D /tmp/refdeb
gh api repos/$R/releases/tags/$T -q ".assets[]|select(.name==\"$F\").digest"; sha256sum /tmp/refdeb/$F
bash $S/ref-app.sh install /tmp/refdeb/<包>.deb                  # 装依赖、中文字体，拷进系统
bash $S/ref-app.sh start --fresh /opt/FlClash/FlClash FlClash    # 程序路径、窗口名；--fresh 回到第一次打开
bash $S/ref-app.sh size 412 860                                  # 手机 App：宽 412 就是手机布局，高里含 32 的标题栏
bash $S/ref-app.sh link 'flclash://install-config?url=http%3A%2F%2F127.0.0.1%3A8088%2Fs%2Fdemo'
bash $S/ref-app.sh click 305 834
bash $S/ref-app.sh shot /tmp/ref/01.png
bash $S/ref-app.sh stop
```

- Clash Verge Rev 是 `start --fresh /usr/bin/clash-verge 'Clash Verge'`，不改窗口大小，链接是 `'clash://install-config?url=http%3A%2F%2F127.0.0.1%3A8088%2Fs%2Fdemo&name=%E6%A0%87%E5%87%86%E7%89%88'`。它先在「首页」弹「导入订阅成功」，约 3 秒内才跳到「订阅」页。
- `install` 会把 `$HOME` 改成别人不可读（`o-rx`），App 用的独立用户读不到这台 orb 的仓库与凭据。
- 坐标按窗口里的逻辑像素算，截图是 2 倍，图上量到的除以 2。
- 照新用户的顺序整个走一遍：我的套餐点「添加」→ 第一次打开 → 确认添加 → 选线路 → 打开开关。每一步截点之前、点之后和过渡的样子（导入中、测速中一闪而过，点完 0.1 秒就截；还截不到就在订阅地址后加 `%3Fslow%3D3`，假服务晚 3 秒才回）。
- 往 App 里填中文（如 FlClash 第一次打开的复述声明）：先点输入框，再 `ref-app.sh paste '<那段话>'`，它全选后粘贴；`x type` 打中文会丢字串字。输入框内容一变弹框会挪，坐标重截再量。
- 再走一遍「已经有别的订阅」的情况：有的 App 这时不会自动换到新的那份。
- 订阅、节点和延迟由 `ref-sub/` 的本机假服务给，App 连不到外网，所以「检测失败」「检查更新失败」是断网造成的，不画。
- 起动后几秒窗口是空白的；报 OpenGL 超时、`setlocale` 警告不影响使用。
- 桌面包和手机版不全一样：长按菜单（桌面用右键）、通知与 VPN 授权框、首页默认卡片，照手机版源码核。
- 没有 Linux 包的 App（星拓）照官方文档 wiki.nextinnet.com 的截图（nextin.wiki 是第三方的非官方百科）和第三方真机截图，参照图存到 `.amp/in/artifacts/ref-nextin/`，抽帧和它并排比。看不到的界面不画；没在真机上试过的步骤登记在 `help/tutorials.ts` 头部注释的出处一段，改画面时同步改，并告诉 xiaobai。

## 2. 截自己网站的底图

```bash
amp orb services ensure
node $S/ours-bg.mjs android /tmp/ours     # android | ios | pc，出 subs.webp、sheet.webp，打印按钮位置与 App 名
```

只在弹层样子或 App 顺序变了时才重截：新截的图里到期时刻、链接尾号每次不同，提醒胶囊被脚本藏掉了，覆盖了视频就跟着变，比版式就行。看过图再覆盖 `panel/frontend/dev/tutorial/` 里的 `ours-subs*.webp`、`ours-sheet*.webp`。「添加到 App」弹层改了样子，或 `common/clients.ts` 里 App 的顺序变了，底图和还原页里点按的位置都要跟着换。

## 3. 写还原页

照最像的一篇抄起：手机 App 抄 `flclash.{html,css,js}`，横屏的抄 `clash-verge.{html,css,js}`。

- 画面是时间的纯函数：动画都经 `scene.js` 的 `to`、`cls`、`text`、`tap` 登记，不用 CSS 动画、过渡和计时器，否则录出来的和看到的不一样。
- 图标自己画，不抄 App 的图标文件。订阅名、节点、IP 只用虚构的（`example.com`、`203.0.113.x`）。
- 点完把手指挪开，不停在「不允许」「取消」这类按钮上。
- 每一章的 `chapter('<id>')` 对应 `help/tutorials.ts` 里的一步。新加一篇还要：`TutorialId` 与 `TUTORIALS` 里登记，App 资料写进 `common/apps.ts`。

边改边抽帧看，不用每次录整段：

```bash
node $S/frames.mjs flclash /tmp/f.png 0,5240,12000,19880     # 第一行打印时长与各章起点
```

抽每章的起点、每次点下去的那一刻和弹窗出来之后，和真 App 的截图放在一起比：字、颜色、位置、按钮名。

改了三篇共用的 `scene.js`、`timeline.js` 或 `base.css`，改前改后各跑一次 `frames.mjs <代号> hash every:500` 再 diff，没差的那篇不用重录。

## 4. 录

一篇要一到两分钟，放后台跑，看到「写好」才算录完：

```bash
amp orb service start tutorial-rec --cwd panel/frontend --command 'npm run tutorial:record -- flclash; sleep infinity'
amp orb service logs tutorial-rec     # 录完 amp orb service stop tutorial-rec
```

产物是 `panel/frontend/src/customer/screens/help/videos/` 下的 mp4、webp、json 三个。同一份源码录两遍，mp4 偶尔有一小段帧不同（实测 FlClash 两遍里一遍差 1 秒的阴影）；只想确认源码改没改画面，用 `frames.mjs <代号> hash every:500` 比，不看 mp4 的字节。体积照现有的：半分钟约 0.8 MB，48 秒约 1.5 MB；看教程的人多半还没连上代理，大出一截就先查画面里有没有一直在动的东西。编码参数在 `record.ts`，不另外压。

## 5. 看，再给 xiaobai 看

1. 在用户端假后端打开教程页，手机宽和宽屏各看一遍：能放、点步骤跳得对、文字和画面对得上。
2. 给他一条点开就登录好、直达这篇的链接，写法见 run-pandora skill「给用户一条登录好的预览链接」，`to` 是 `%2Fhelp%3Ftutorial%3D<代号>`。做完先给他看，他说可以再推 `dev`。
3. 产物在 `panel/frontend/` 下，照 verify skill 先过草稿 PR。上线后核正式域名上 mp4 回 206、CSP 有 `media-src 'self'`。
