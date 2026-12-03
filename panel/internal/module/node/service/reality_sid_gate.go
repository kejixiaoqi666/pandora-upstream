package service

import (
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/repo"
)

// Reality 专属 short_id 的能力门：订阅水印开着时，订阅按凭据把 Reality 线路的 short_id 改成
// 「原 short_id 前 4 字节 + 4 字节凭据码」（subscription/render/sid_mark.go）。旧节点端只认原值，
// 改了握手就被拒，所以只给全部在线实例都报了 FeatureRealitySIDMark 的服务器打标；服务器不在线也算不支持。

// FeatureRealitySIDMark 是「节点端 Reality 认专属 short_id」的能力名（Hello.features），与 pdnd `panel/types.go` 同值。
const FeatureRealitySIDMark = "reality_sid_mark_v1"

// markRealitySID 给支持专属 short_id 的服务器上的候选节点打标；是否 Reality 由渲染端再判。每台服务器只查一次能力。
func markRealitySID(rows []repo.DeliveryNodeRow, supported func(uuid.UUID) bool) {
	memo := map[uuid.UUID]bool{}
	for i := range rows {
		ok, seen := memo[rows[i].ServerID]
		if !seen {
			ok = supported(rows[i].ServerID)
			memo[rows[i].ServerID] = ok
		}
		rows[i].RealitySIDMark = ok
	}
}

// realitySIDMarkSupported 报告这台服务器的在线实例是否都认专属 short_id。
func (s *Service) realitySIDMarkSupported(serverID uuid.UUID) bool {
	return s.featureSupported(serverID, FeatureRealitySIDMark)
}
