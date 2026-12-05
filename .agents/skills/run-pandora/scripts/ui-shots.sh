#!/usr/bin/env bash
# 一条命令截一组页面：假后端、免点登录、每个地址 × 宽度 × 浅深色各一张，最后拼一张总览图。
# 用法（仓库根）：bash .agents/skills/run-pandora/scripts/ui-shots.sh <admin|customer> <输出目录> <hash 路由>...
#   例：bash .agents/skills/run-pandora/scripts/ui-shots.sh customer .amp/in/artifacts/shots/after /subs /plans
# 环境变量：PORT 覆盖端口（缺省用户端 5181、后台 5182）；WIDTHS 覆盖宽度（缺省用户端 "375 1280"、后台 "1280"）；
#   THEMES 覆盖主题（缺省 "light dark"）；NO_LOGIN=1 不登录（截首页、登录页）。
# 页面常驻：每种宽度 × 主题只刷新一次，地址之间改 location.hash，等「没有 aria-busy、正文变了且连续几帧不再变」就截，
# 不用固定 sleep。动画与过渡由注入的样式关掉。要截图逐像素对比时，假后端用 PANDORA_MOCK_NOW 起（见 SKILL.md）。
set -euo pipefail
APP=$1; OUT=$2; shift 2
case $APP in
  admin) PORT=${PORT:-5182}; EMAIL=admin@example.test; WIDTHS=${WIDTHS:-1280} ;;
  customer) PORT=${PORT:-5181}; EMAIL=user@example.test; WIDTHS=${WIDTHS:-"375 1280"} ;;
  *) echo "app 只能是 admin 或 customer" >&2; exit 2 ;;
esac
THEMES=${THEMES:-"light dark"}
PASS=pandora-dev-pass   # 假后端夹具口令（panel/frontend/dev/mock-api.ts 的 MOCK_ACCOUNTS），不是真口令
BASE="http://localhost:$PORT"
A=(agent-browser --session "shots-$APP-$PORT")
mkdir -p "$OUT"
OUT_ABS=$(cd "$OUT" && pwd)

"${A[@]}" open "$BASE/#/login" >/dev/null
"${A[@]}" set media light reduced-motion >/dev/null 2>&1 || true
if [ "${NO_LOGIN:-}" != 1 ]; then
  # 免点登录：页面里直接调登录接口拿 refresh cookie，再写上会话提示（core/token.ts 的 sessionHintKey），刷新后应用自己续上会话。
  # 浏览器会话里已有能续上的登录就不再登：每登一次假后端就多一台「登录的设备」，改前改后两次截图会不一样
  st=$("${A[@]}" eval "fetch('v1/auth/refresh',{method:'POST',credentials:'include'}).then(r=>r.ok?200:fetch('v1/auth/login',{method:'POST',credentials:'include',headers:{'Content-Type':'application/json'},body:JSON.stringify({email:'$EMAIL',password:'$PASS'})}).then(x=>x.status)).then(s=>{if(s===200)localStorage.setItem('pandora-$APP-session','1');return s})")
  [ "$st" = 200 ] || { echo "登录失败（HTTP $st）：假后端在 $BASE 吗？" >&2; exit 1; }
fi

# 关动画、过渡与光标闪烁（dev 服务没有 CSP，可以注入样式）
CALM="(()=>{const s=document.createElement('style');s.textContent='*,*::before,*::after{transition:none!important;animation:none!important;caret-color:transparent!important;scroll-behavior:auto!important}';document.head.appendChild(s);return 1})()"
# 就绪：没有 aria-busy、正文有字、和上一页不同，且正文与页高 400ms 内没再变（等数据回来，不是固定 sleep：
# 只看侧栏文字会在主区还空着时就截）
READY="(()=>{const w=window,n=performance.now();const t=document.body.innerText+'|'+document.documentElement.scrollHeight;const ok=!document.querySelector('[aria-busy=true]')&&document.body.innerText.trim().length>40&&document.body.innerText!==w.__shotPrev;if(!ok||w.__shotLast!==t){w.__shotLast=t;w.__shotAt=n;return false}return n-w.__shotAt>=400})()"

shots=()
for w in $WIDTHS; do
  h=900; [ "$w" = 375 ] && h=812
  "${A[@]}" set viewport "$w" "$h" 2 >/dev/null
  for theme in $THEMES; do
    "${A[@]}" eval "localStorage.setItem('pandora-theme','$theme')" >/dev/null
    "${A[@]}" open "$BASE/#$1" >/dev/null
    "${A[@]}" reload >/dev/null
    "${A[@]}" eval "$CALM" >/dev/null
    "${A[@]}" eval "window.__shotPrev=null" >/dev/null
    for route in "$@"; do
      "${A[@]}" eval "location.hash='#$route';window.scrollTo(0,0);window.__shotLast=null;1" >/dev/null
      "${A[@]}" wait --fn "$READY" --timeout 15000 >/dev/null || echo "警告：$route $w $theme 15 秒内没就绪，照截" >&2
      "${A[@]}" eval "window.__shotPrev=document.body.innerText;1" >/dev/null
      name=$(echo "$route" | tr '/?=&' '____' | sed 's/^_//'); [ -n "$name" ] || name=home
      f="$OUT_ABS/$APP-$name-$w-$theme.png"
      "${A[@]}" screenshot "$f" >/dev/null
      shots+=("$f")
      echo "$f"
    done
  done
done
# 总览图：便于一次 view_media 看全部状态（JPEG、每格 480 宽，控制在 5 MB 以内）
if command -v magick >/dev/null && [ ${#shots[@]} -gt 1 ]; then
  magick montage "${shots[@]}" -resize 480x -quality 82 -tile "$(( $(echo $WIDTHS | wc -w) * $(echo $THEMES | wc -w) ))x" \
    -geometry +8+8 -background '#888' "$OUT_ABS/$APP-contact.jpg"
  echo "$OUT_ABS/$APP-contact.jpg"
fi
