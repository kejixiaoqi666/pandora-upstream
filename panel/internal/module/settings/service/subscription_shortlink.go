package service

import (
	"net/url"
	"strings"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// importShortlinkMaxLen 是短链转换网站地址的长度上限。
const importShortlinkMaxLen = 200

// normalizeImportShortlink 校验导入页的短链转换网站地址：空串表示不显示；
// 否则只收 https://主机[/路径]，不带账号密码、查询串与锚点（它原样放进导入页的链接里）。
func normalizeImportShortlink(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	bad := errs.Invalid(map[string]string{
		"import_shortlink_url": "要填 https:// 开头的网址，不带 ? 和 #",
	})
	if len(v) > importShortlinkMaxLen {
		return "", errs.Invalid(map[string]string{
			"import_shortlink_url": "网址太长，最多 200 个字符",
		})
	}
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(v, "#") || u.Opaque != "" ||
		strings.ContainsAny(v, " \t\r\n\"'<>\\") {
		return "", bad
	}
	return u.String(), nil
}
