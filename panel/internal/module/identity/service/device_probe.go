package service

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// 设备特征（2026-11-10 第 3 批 d，迁移 00128）：用户端登录后上报一次平台、屏幕、核数、时区，
// 按（用户, 设备串, 来源 IP）去重计次，只给后台的关联团伙用。特征很粗、可伪造，所以团伙只在「同设备 + 同 IP」时连线。
// 来源 IP 只存 HMAC（与审计 ip_hash 同一用途串）与封存密文。

const (
	// DeviceProbeRetentionDays 是设备特征的保留期（按最近一次出现算）
	DeviceProbeRetentionDays = 90
	// deviceProbesPerUser 是每个用户最多记几组（设备, IP）；满了只更新已有的，不再新增
	deviceProbesPerUser = 50
)

// deviceProbeAAD 是设备特征里来源 IP 密文的 AAD。
var deviceProbeAAD = []byte("user_device_probes.ip")

// DeviceReport 是用户端上报的设备特征。
type DeviceReport struct {
	Platform string
	Screen   string
	Cores    int
	Timezone string
}

var (
	screenRe   = regexp.MustCompile(`^[0-9]{2,5}x[0-9]{2,5}(@[0-9]{1,2}(\.[0-9]{1,2})?)?$`)
	platformRe = regexp.MustCompile(`^[A-Za-z0-9 ._()/-]{0,32}$`)
	tzRe       = regexp.MustCompile(`^[A-Za-z0-9_+/-]{0,64}$`)
)

// deviceKey 校验并拼出设备串「平台|屏幕|核数|时区」；不合规的字段标到对应键。
func deviceKey(in DeviceReport) (string, error) {
	fields := map[string]string{}
	platform := strings.TrimSpace(in.Platform)
	if !platformRe.MatchString(platform) {
		fields["platform"] = "平台标识不合规"
	}
	screen := strings.TrimSpace(in.Screen)
	if screen != "" && !screenRe.MatchString(screen) {
		fields["screen"] = "屏幕尺寸格式应为 宽x高 或 宽x高@倍率"
	}
	if in.Cores < 0 || in.Cores > 1024 {
		fields["cores"] = "核数应在 0–1024 之间"
	}
	tz := strings.TrimSpace(in.Timezone)
	if !tzRe.MatchString(tz) {
		fields["timezone"] = "时区不合规"
	}
	if len(fields) > 0 {
		return "", errs.Invalid(fields)
	}
	if platform == "" && screen == "" && in.Cores == 0 && tz == "" {
		return "", errs.Invalid(map[string]string{"platform": "没有可记的设备特征"})
	}
	key := fmt.Sprintf("%s|%s|%d|%s", platform, screen, in.Cores, tz)
	if utf8.RuneCountInString(key) > 128 {
		return "", errs.Invalid(map[string]string{"platform": "设备特征过长"})
	}
	return key, nil
}

// ReportDevice 记一次本人的设备特征。没有来源 IP（不经 HTTP 的调用）或是运维请求时不记。
// 开关 security.device_probe 关着时校验照做、照样回成功，只是什么都不记：用户端每次登录都自动上报，回 503 会让每次登录
// 都在服务端记一条 5xx 错误日志，也会让上报方看出采集开没开（这份数据是给后台抓团伙用的）。
func (s *Service) ReportDevice(ctx context.Context, in DeviceReport) error {
	p, err := principal(ctx)
	if err != nil {
		return err
	}
	device, err := deviceKey(in)
	if err != nil {
		return err
	}
	on, err := s.settings.SwitchEnabled(ctx, settingssvc.SwitchSecurityDeviceProbe)
	if err != nil {
		return errs.Wrap(errs.Internal, err)
	}
	if !on {
		return nil
	}
	// 我们自己的运维登录不进团伙（不是用户的设备）
	meta := reqmeta.From(ctx)
	ip := meta.IP
	if ip == "" || meta.Ops {
		return nil
	}
	sealer, err := s.keys.Sealer()
	if err != nil {
		return errs.Wrap(errs.Internal, err)
	}
	enc, err := sealer.Seal([]byte(ip), deviceProbeAAD)
	if err != nil {
		return errs.Wrap(errs.Internal, err)
	}
	hash := s.keys.HMAC(crypto.InfoHMACIP, []byte(ip))
	now := s.now()
	return s.tx.Do(ctx, func(ctx context.Context) error {
		hit, err := s.repo.TouchDeviceProbe(ctx, p.UserID, device, hash, enc, now)
		if err != nil || hit {
			return err
		}
		_, err = s.repo.InsertDeviceProbe(ctx, p.UserID, device, hash, enc, now, deviceProbesPerUser)
		return err
	})
}

// PurgeDeviceProbes 删 before 之前最后出现的设备特征，最多 batch 行（保留期任务用）。
func (s *Service) PurgeDeviceProbes(ctx context.Context, before time.Time, batch int) (int, error) {
	return s.repo.PurgeDeviceProbes(ctx, before, batch)
}
