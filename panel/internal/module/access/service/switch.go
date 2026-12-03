package service

import (
	"context"
	"fmt"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

// 访问留证的总开关（后台「开关」里的 security.access_evidence，迁移 00209：新装种为关闭，升级时近 35 天有节点上报过的种为开启）。
// 留证记的是「哪个账号、从哪个来源地址、在什么时候、连了哪个目标域名或 IP 的哪个端口」，属敏感数据，所以装好以后缺省不收：
//   - 关着时面板不向节点声明 access_v1（node 的会话建立时问 Enabled），节点不上传；开关切换提交后 node 让声明结果对不上的会话重连、重新协商；
//   - 关掉之前就连着、还没重连的节点还会发，IngestAccess 收到就丢、照样让会话回 ack（节点推进游标，不无限重发）；
//   - 已经入库的行不动，照常按保留期清理、后台照常能查。
// 读开关出错时不猜：入账返回错误（会话不回 ack，节点稍后重发），健康检查返回错误；只有建流协商按「声明」处理，
// 因为每一份上报进来时还会再判一次。开关管的是面板收不收、存不存。节点本机记不记由节点自己的 access.json 定。

// SwitchReader 读降级开关（settings 模块实现）。
type SwitchReader interface {
	SwitchEnabled(ctx context.Context, code string) (bool, error)
}

// UseSwitches 只在启动装配时调用（不并发安全）。没接上就一律按关处理。
func (s *Service) UseSwitches(r SwitchReader) { s.switches = r }

// Enabled 回答面板现在收不收访问留证。没接开关读取端按关；读开关出错原样返回错误，由调用方决定怎么处理。
func (s *Service) Enabled(ctx context.Context) (bool, error) {
	if s.switches == nil {
		return false, nil
	}
	on, err := s.switches.SwitchEnabled(ctx, settingssvc.SwitchSecurityAccessEvidence)
	if err != nil {
		return false, fmt.Errorf("access: 读访问留证开关: %w", err)
	}
	return on, nil
}
