package service

import (
	"context"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/render"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
)

// Watermarker 告诉订阅服务现在要不要给订阅正文加水印；防御中心的 service 满足它。
// 可选端口（不进 MissingPorts）：没接就不加。
type Watermarker interface {
	WatermarkOn() bool
}

// UseWatermark 只在启动装配时调用（不并发安全）。
func (s *Service) UseWatermark(w Watermarker) { s.wm = w }

// markFor 是一份凭据的固定标记：凭据 id 的 HMAC，换链接换凭据后标记跟着变。
func markFor(h Hasher, credID uuid.UUID) string {
	return render.MarkFromDigest(h.HMAC(crypto.InfoHMACSubWatermark, credID[:]))
}

// watermarkMark 返回启用了正文水印时的凭据标记，空串表示这次不下发水印。
func (s *Service) watermarkMark(d *Delivery, f render.Format, credID uuid.UUID) string {
	if s.wm == nil || !s.wm.WatermarkOn() || !render.WatermarkFormat(f) {
		return ""
	}
	return markFor(d.Hasher, credID)
}

// applyWatermark 在开关打开时把标记写进正文；不支持的格式原样返回。
func (s *Service) applyWatermark(d *Delivery, body []byte, f render.Format, credID uuid.UUID) []byte {
	mark := s.watermarkMark(d, f, credID)
	if mark == "" {
		return body
	}
	return render.Watermark(body, f, mark)
}

// sniMarkFor 是一份凭据的专属 SNI 短码：与水印同为凭据 id 的 HMAC，但用独立的 info，两者互相推不出。
func sniMarkFor(h Hasher, credID uuid.UUID) string {
	return render.SNIMarkFromDigest(h.HMAC(crypto.InfoHMACSubSNIMark, credID[:]))
}

// sidMarkFor 是一份凭据的 Reality 专属 short_id 凭据码（4 字节十六进制），独立的 info，与水印、SNI 短码互相推不出。
func sidMarkFor(h Hasher, credID uuid.UUID) string {
	return render.SIDMarkFromDigest(h.HMAC(crypto.InfoHMACSubSIDMark, credID[:]))
}

// applyLineMarks 在水印开关打开时给线路打凭据标记：hy2 / tuic 拼专属 SNI（render.WithSNIMark），
// 节点端支持的 Reality 线路换专属 short_id（render.WithSIDMark）。都只改副本。内鬼组拿的是假线路，调用方不调。
func (s *Service) applyLineMarks(d *Delivery, nodes []render.Node, credID uuid.UUID) []render.Node {
	if s.wm == nil || !s.wm.WatermarkOn() {
		return nodes
	}
	nodes = render.WithSNIMark(nodes, sniMarkFor(d.Hasher, credID))
	return render.WithSIDMark(nodes, sidMarkFor(d.Hasher, credID))
}

// MarkOwner 是一个水印标记查回的凭据归属。
type MarkOwner struct {
	Mark           string
	UserID         uuid.UUID
	CredentialID   uuid.UUID
	SubscriptionID uuid.UUID
	Revoked        bool
}

// MarkOwners 从一段文本里找出所有水印标记，查回各自的凭据与账号；认不出的标记不返回。
func (s *Service) MarkOwners(ctx context.Context, text string) ([]MarkOwner, error) {
	marks := render.ExtractMarks(text)
	sniMarks := render.ExtractSNIMarks(text)
	sidMarks := render.ExtractSIDMarks(text)
	if len(marks) == 0 && len(sniMarks) == 0 && len(sidMarks) == 0 {
		return nil, nil
	}
	d, err := s.needDelivery()
	if err != nil {
		return nil, err
	}
	refs, err := s.repo.CredentialRefs(ctx)
	if err != nil {
		return nil, err
	}
	want := make(map[string]struct{}, len(marks)+len(sniMarks))
	for _, m := range marks {
		want[m] = struct{}{}
	}
	for _, m := range sniMarks {
		want[m] = struct{}{}
	}
	// short_id 凭据码是十六进制，可能与 base32 的 SNI 短码同形：单独一张表，只和 sidMarkFor 比
	wantSID := make(map[string]struct{}, len(sidMarks))
	for _, m := range sidMarks {
		wantSID[m] = struct{}{}
	}
	var out []MarkOwner
	for _, r := range refs {
		owner := func(m string) MarkOwner {
			return MarkOwner{Mark: m, UserID: r.UserID, CredentialID: r.ID, SubscriptionID: r.SubscriptionID, Revoked: r.Status != "active"}
		}
		// 正文水印、专属 SNI 短码、专属 short_id 码各算一次，哪个命中就按哪个报
		for _, m := range [...]string{markFor(d.Hasher, r.ID), sniMarkFor(d.Hasher, r.ID)} {
			if _, ok := want[m]; ok {
				out = append(out, owner(m))
			}
		}
		if len(wantSID) > 0 {
			if m := sidMarkFor(d.Hasher, r.ID); m != "" {
				if _, ok := wantSID[m]; ok {
					out = append(out, owner(m))
				}
			}
		}
	}
	return out, nil
}
