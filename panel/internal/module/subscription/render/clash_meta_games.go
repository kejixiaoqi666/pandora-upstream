package render

// 游戏与系统更新的大流量下载（12-07 用户定）：单独一个「游戏苹果微软下载」手选组，缺省 DIRECT（不耗节点流量、走国内 CDN 更快），
// 用户需要时可在客户端改成节点选择。覆盖 Steam 下载与登录地域判定、Epic、战网、EA、育碧、拳头、GOG、主机游戏、
// Windows / Visual Studio / Apple 系统更新；Steam 商店、社区、创意工坊、头像等页面仍走节点选择（国内直连常打不开）。
// 来源：用户提供的参考配置第 1、2 段（下载段在前，商店段在后，顺序不能换：更具体的下载域名要先命中）。
// 排在流媒体规则之后、通用直连尾段之前；只写 DOMAIN / DOMAIN-SUFFIX / DOMAIN-KEYWORD / IP-CIDR，不引用 GEOSITE 与规则集。

const clashMetaGameGroup = "游戏苹果微软下载"

// 缺省 DIRECT 排第一；需要时手选节点选择。
const clashMetaGameGroupLine = "  - {name: " + clashMetaGameGroup + ", type: select, proxies: [DIRECT, 节点选择]}"

const clashMetaGameRules = `  - DOMAIN-SUFFIX,cm.steampowered.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,steamcontent.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,steamserver.net,游戏苹果微软下载
  - DOMAIN,client-download.steampowered.com,游戏苹果微软下载
  - DOMAIN,content-origin.steampowered.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,cs.steampowered.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,hsar.steampowered.com.edgesuite.net,游戏苹果微软下载
  - DOMAIN,steamcdn-a.akamaihd.net,游戏苹果微软下载
  - DOMAIN,steampipe.akamaized.net,游戏苹果微软下载
  - DOMAIN,steampipe-kr.akamaized.net,游戏苹果微软下载
  - DOMAIN,steampipe-partner.akamaized.net,游戏苹果微软下载
  - DOMAIN,f3b7q2p3.ssl.hwcdn.net,游戏苹果微软下载
  - DOMAIN,a4e8s8k3.map2.ssl.hwcdn.net,游戏苹果微软下载
  - DOMAIN,steam.apac.qtlglb.com,游戏苹果微软下载
  - DOMAIN,steam.naeu.qtlglb.com,游戏苹果微软下载
  - DOMAIN,steam.eca.qtlglb.com,游戏苹果微软下载
  - DOMAIN,steam.ru.qtlglb.com,游戏苹果微软下载
  - DOMAIN,edge.steam-dns.top.comcast.net,游戏苹果微软下载
  - DOMAIN,edge.steam-dns-2.top.comcast.net,游戏苹果微软下载
  - DOMAIN-SUFFIX,bscstorage.net,游戏苹果微软下载
  - DOMAIN-SUFFIX,trpcdn.net,游戏苹果微软下载
  - DOMAIN-SUFFIX,eccdnx.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,pinyuncloud.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,clngaa.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,ksyna.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,pphimalayanrt.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,queniujq.cn,游戏苹果微软下载
  - DOMAIN-SUFFIX,8686c.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,wmsjsteam.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,steamchina.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,wmsj.cn,游戏苹果微软下载
  - DOMAIN-SUFFIX,tnkjmec.com,游戏苹果微软下载
  - DOMAIN,epicgames-download1.akamaized.net,游戏苹果微软下载
  - DOMAIN,epicgames-download1-1251447533.file.myqcloud.com,游戏苹果微软下载
  - DOMAIN,download.epicgames.com,游戏苹果微软下载
  - DOMAIN,download2.epicgames.com,游戏苹果微软下载
  - DOMAIN,download3.epicgames.com,游戏苹果微软下载
  - DOMAIN,download4.epicgames.com,游戏苹果微软下载
  - DOMAIN,fastly-download.epicgames.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,epicgamescdn.com,游戏苹果微软下载
  - DOMAIN,blzddist1-a.akamaihd.net,游戏苹果微软下载
  - DOMAIN,blzddist2-a.akamaihd.net,游戏苹果微软下载
  - DOMAIN,blzddist3-a.akamaihd.net,游戏苹果微软下载
  - DOMAIN,blzddistkr1-a.akamaihd.net,游戏苹果微软下载
  - DOMAIN,level3.blizzard.com,游戏苹果微软下载
  - DOMAIN,cdn.blizzard.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,battlenet.com.cn,游戏苹果微软下载
  - DOMAIN-SUFFIX,blzstatic.cn,游戏苹果微软下载
  - DOMAIN,origin-a.akamaihd.net,游戏苹果微软下载
  - DOMAIN,ssl-lvlt.cdn.ea.com,游戏苹果微软下载
  - DOMAIN,lvlt.cdn.ea.com,游戏苹果微软下载
  - DOMAIN,gog-cdn-fastly.gog.com,游戏苹果微软下载
  - DOMAIN,uplaypc-s-ubisoft.cdn.ubi.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,riotcdn.net,游戏苹果微软下载
  - DOMAIN,assets1.xboxlive.com,游戏苹果微软下载
  - DOMAIN,assets2.xboxlive.com,游戏苹果微软下载
  - DOMAIN,xvcf1.xboxlive.com,游戏苹果微软下载
  - DOMAIN,xvcf2.xboxlive.com,游戏苹果微软下载
  - DOMAIN,d1.xboxlive.com,游戏苹果微软下载
  - DOMAIN,d2.xboxlive.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,dlassets.xboxlive.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,dlassets2.xboxlive.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,nsatc.net,游戏苹果微软下载
  - DOMAIN-SUFFIX,dl.playstation.net,游戏苹果微软下载
  - DOMAIN-SUFFIX,update.playstation.net,游戏苹果微软下载
  - DOMAIN-SUFFIX,atum.hac.lp1.d4c.nintendo.net,游戏苹果微软下载
  - DOMAIN-SUFFIX,ctest.cdn.nintendo.net,游戏苹果微软下载
  - DOMAIN-SUFFIX,windowsupdate.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,delivery.mp.microsoft.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,update.microsoft.com,游戏苹果微软下载
  - DOMAIN,download.microsoft.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,msftconnecttest.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,msftncsi.com,游戏苹果微软下载
  - DOMAIN,swcdn.apple.com,游戏苹果微软下载
  - DOMAIN,swdist.apple.com,游戏苹果微软下载
  - DOMAIN,swscan.apple.com,游戏苹果微软下载
  - DOMAIN,appldnld.apple.com,游戏苹果微软下载
  - DOMAIN,updates-http.cdn-apple.com,游戏苹果微软下载
  - DOMAIN,updates.cdn-apple.com,游戏苹果微软下载
  - DOMAIN,osxapps.itunes.apple.com,游戏苹果微软下载
  - DOMAIN,iosapps.itunes.apple.com,游戏苹果微软下载
  - DOMAIN-SUFFIX,steamcommunity.com,节点选择
  - DOMAIN,steamcommunity-a.akamaihd.net,节点选择
  - DOMAIN-SUFFIX,steamusercontent.com,节点选择
  - DOMAIN,steamusercontent-a.akamaihd.net,节点选择
  - DOMAIN,steamuserimages-a.akamaihd.net,节点选择
  - DOMAIN-SUFFIX,steampowered.com,节点选择
  - DOMAIN,steamstore-a.akamaihd.net,节点选择
  - DOMAIN-SUFFIX,steamstatic.com,节点选择
  - DOMAIN,steambroadcast.akamaized.net,节点选择
  - DOMAIN,steamvideo-a.akamaihd.net,节点选择
  - DOMAIN-SUFFIX,steam-chat.com,节点选择
  - DOMAIN-SUFFIX,steam-api.com,节点选择
  - DOMAIN-SUFFIX,steamgames.com,节点选择
  - DOMAIN-SUFFIX,s.team,节点选择`
