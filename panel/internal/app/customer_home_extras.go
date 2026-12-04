package app

// 用户端首页的两节附加内容：覆盖地区（node 的在用节点按国家计数）与下载 App（settings 的客户端下载，公开口径）。
// 两者都是锦上添花：读失败只记 Warn、这一节不出，不让整个首页消失。随首页其余部分一起缓存（customer_home.go）。

import (
	"context"

	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/webapp"
	"go.uber.org/zap"
)

// homeRegionReader 是首页要的地区计数；*nodesvc.Service 满足。
type homeRegionReader interface {
	RegionCounts(ctx context.Context) ([]nodesvc.RegionCount, error)
}

// homeDownloadsReader 是首页要的客户端下载（只含合规的行）；*settingssvc.Service 满足。
type homeDownloadsReader interface {
	PublicDownloads(ctx context.Context) (settingssvc.Downloads, error)
}

// useExtras 装配两节附加内容的来源；不调就没有这两节（测试里多数用例不关心）。
func (p *customerHome) useExtras(r homeRegionReader, d homeDownloadsReader) {
	p.regions, p.downloads = r, d
}

func (p *customerHome) loadRegions(ctx context.Context) []webapp.HomeRegion {
	if p.regions == nil {
		return nil
	}
	counts, err := p.regions.RegionCounts(ctx)
	if err != nil {
		plog.From(ctx).Warn("读取节点地区失败，首页不出覆盖地区", zap.Error(err))
		return nil
	}
	out := make([]webapp.HomeRegion, 0, len(counts))
	for _, c := range counts {
		name, ok := homeRegionNames[c.Code]
		if !ok {
			continue // 叫不出中文名的地区不展示，免得出现一个光秃秃的代码
		}
		out = append(out, webapp.HomeRegion{Code: c.Code, Name: name, Nodes: c.Nodes})
	}
	return out
}

func (p *customerHome) loadApps(ctx context.Context) []webapp.HomeApp {
	if p.downloads == nil {
		return nil
	}
	d, err := p.downloads.PublicDownloads(ctx)
	if err != nil {
		plog.From(ctx).Warn("读取客户端下载失败，首页不出下载 App", zap.Error(err))
		return nil
	}
	var out []webapp.HomeApp
	// 按系统固定顺序分组（与用户端 Device 同序），同系统内保持后台填写的顺序
	for _, plat := range []string{settingssvc.DownloadPlatformIOS, settingssvc.DownloadPlatformAndroid, settingssvc.DownloadPlatformMac, settingssvc.DownloadPlatformWindows} {
		for _, a := range d.Apps {
			if a.Platform == plat {
				out = append(out, webapp.HomeApp{Platform: homePlatformNames[plat], Name: a.Name, URL: a.URL})
			}
		}
	}
	return out
}

// homePlatformNames 的展示名同时用来对上首页「下载 App」页签的写死文案（webapp/home_render.go 的 homePlatforms），改名两处同改。
var homePlatformNames = map[string]string{
	settingssvc.DownloadPlatformIOS:     "iPhone / iPad",
	settingssvc.DownloadPlatformAndroid: "安卓",
	settingssvc.DownloadPlatformMac:     "Mac",
	settingssvc.DownloadPlatformWindows: "Windows",
}

// homeRegionNames 是常见节点地区的中文名；不在表里的地区首页不展示。
var homeRegionNames = map[string]string{
	"HK": "中国香港", "TW": "中国台湾", "MO": "中国澳门", "JP": "日本", "KR": "韩国", "SG": "新加坡",
	"US": "美国", "CA": "加拿大", "GB": "英国", "DE": "德国", "FR": "法国", "NL": "荷兰", "AT": "奥地利",
	"CH": "瑞士", "IT": "意大利", "ES": "西班牙", "SE": "瑞典", "FI": "芬兰", "IE": "爱尔兰", "PL": "波兰",
	"RU": "俄罗斯", "TR": "土耳其", "AU": "澳大利亚", "NZ": "新西兰", "IN": "印度", "TH": "泰国",
	"VN": "越南", "PH": "菲律宾", "MY": "马来西亚", "ID": "印度尼西亚", "AE": "阿联酋", "IL": "以色列",
	"BR": "巴西", "AR": "阿根廷", "MX": "墨西哥", "CL": "智利", "ZA": "南非", "EG": "埃及", "NG": "尼日利亚",
	"KH": "柬埔寨", "MN": "蒙古", "KZ": "哈萨克斯坦", "UA": "乌克兰", "PT": "葡萄牙", "BE": "比利时",
	"DK": "丹麦", "NO": "挪威", "CZ": "捷克", "RO": "罗马尼亚", "HU": "匈牙利", "GR": "希腊", "LU": "卢森堡",
}
