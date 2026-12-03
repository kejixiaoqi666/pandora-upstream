package service

import (
	"context"
	"errors"
	"net"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 观察组（迁移 00213）：怀疑有内鬼、还不能确定是谁时，把一批订阅隔离进观察组，组内订阅拉到的线路里按组配置把真地址
// 换成诱饵地址（subscription 的 deliverableNodes，拉取与私有 DoH 同一口径）。多组各配指向不同 IP 的诱饵，哪组的诱饵被封，
// 内鬼就在哪组；查清后正常订阅放回，确认的升内鬼组。成员按订阅、只追加事件；不换节点身份（只是怀疑，不误伤正常用户）。
// 内鬼组优先：内鬼账号的订阅不进观察组，下发时也不套诱饵。发布开关 release.security.watch_groups 关着时不下发诱饵、不能入组。

// 观察组的审计动作。
const (
	ActionWatchGroupCreate  = "guard.watch_group.create"
	ActionWatchGroupUpdate  = "guard.watch_group.update"
	ActionWatchGroupClose   = "guard.watch_group.close"
	ActionWatchGroupBaits   = "guard.watch_group.baits"
	ActionWatchMemberJoin   = "guard.watch_member.join"
	ActionWatchMemberSplit  = "guard.watch_member.split"
	ActionWatchMemberRemove = "guard.watch_member.release"
	ActionWatchMemberUp     = "guard.watch_member.promote"
)

// 观察组的上限：每组诱饵条数、名称与备注长度。
const (
	watchBaitMax  = 100
	watchNameMax  = 40
	watchNoteMax  = 200
	watchHostMax  = 253
	watchGroupMax = 50 // 开着的观察组最多这么多个
)

// WatchCandidate 是订阅侧交来的一份订阅的事实；拉取窗口查询时带上窗口内成功拉取的次数、来源数与首末时间。
type WatchCandidate struct {
	SubscriptionID uuid.UUID
	UserID         uuid.UUID
	UID            int64
	Reseller       bool
	Pulls, IPs     int
	FirstAt        time.Time
	LastAt         time.Time
}

// WatchSource 由 subscription 经 app 适配器实现：按拉取窗口、按订阅号或 id 取订阅。
type WatchSource interface {
	PulledSubscriptions(ctx context.Context, from, to time.Time, limit int) ([]WatchCandidate, error)
	SubscriptionsByUID(ctx context.Context, uids []int64) ([]WatchCandidate, error)
	SubscriptionsByID(ctx context.Context, ids []uuid.UUID) ([]WatchCandidate, error)
}

// UseWatchSource 接上订阅侧的查询端口。
func (s *Service) UseWatchSource(w WatchSource) { s.watchSrc = w }

// watchBait 是快照里的一条诱饵：真地址换成 host，port 为 0 时端口不变。
type watchBait struct {
	host string
	port int
}

// watchSnap 是观察组的进程内快照：订阅在哪组、各组的诱饵。只读，换整份。
type watchSnap struct {
	member map[uuid.UUID]int64
	baits  map[int64]map[string]watchBait
}

// WatchBait 回答这份订阅拉到的线路里，真地址 host 要不要换成诱饵：开关开着、订阅在某个观察组里、那组给这个地址配了诱饵。
// 只读进程内快照，订阅拉取热路径用，不查库。port 为 0 表示端口不变。
func (s *Service) WatchBait(subscriptionID uuid.UUID, host string) (string, int, bool) {
	if !s.watchOn.Load() {
		return "", 0, false
	}
	snap := s.watchSnap.Load()
	if snap == nil {
		return "", 0, false
	}
	gid, ok := snap.member[subscriptionID]
	if !ok {
		return "", 0, false
	}
	b, ok := snap.baits[gid][strings.ToLower(host)]
	return b.host, b.port, ok
}

// loadWatchGroups 重读发布开关与观察组换进快照（Reload 与每次改动提交后调）。读开关出错按关处理（新功能的口径）。
// 读库到换快照这一段拿着 watchMu：提交后的重读排在正在进行的定时重读之后，不会被它用旧数据冲掉。
func (s *Service) loadWatchGroups(ctx context.Context) error {
	on := false
	if s.switches != nil {
		var err error
		if on, err = s.switches.SwitchEnabled(ctx, settingssvc.SwitchReleaseWatchGroups); err != nil {
			s.watchOn.Store(false)
			return err
		}
	}
	s.watchOn.Store(on)
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	members, err := s.repo.CurrentWatchMembers(ctx, 0)
	if err != nil {
		return err
	}
	baits, err := s.repo.AllWatchBaits(ctx)
	if err != nil {
		return err
	}
	snap := &watchSnap{member: make(map[uuid.UUID]int64, len(members)), baits: map[int64]map[string]watchBait{}}
	for _, m := range members {
		if m.GroupID != nil {
			snap.member[m.SubscriptionID] = *m.GroupID
		}
	}
	for _, b := range baits {
		g := snap.baits[b.GroupID]
		if g == nil {
			g = map[string]watchBait{}
			snap.baits[b.GroupID] = g
		}
		wb := watchBait{host: b.BaitHost}
		if b.BaitPort != nil {
			wb.port = *b.BaitPort
		}
		g[b.RealHost] = wb
	}
	s.watchSnap.Store(snap)
	return nil
}

// refreshWatch 在改动提交后重读快照；失败只影响生效时间（下一次定时重读会补上），不让已提交的改动报错。
func (s *Service) refreshWatch(ctx context.Context) {
	_ = s.loadWatchGroups(context.WithoutCancel(ctx))
}

// WatchBaitView 是一条诱饵配置。
type WatchBaitView struct {
	RealHost string
	BaitHost string
	BaitPort int
}

// WatchGroupView 是一个观察组：名称、备注、当前成员数、诱饵配置。
type WatchGroupView struct {
	ID        int64
	Name      string
	Note      string
	Closed    bool
	CreatedAt time.Time
	Members   int
	Baits     []WatchBaitView
}

// WatchGroupInput 是新建或修改观察组的输入。
type WatchGroupInput struct {
	Name string
	Note string
}

// WatchEnabled 报告观察组发布开关是否开着（后台页面提示用）。
func (s *Service) WatchEnabled() bool { return s.watchOn.Load() }

// ListWatchGroups 列出观察组（带成员数与诱饵）；includeClosed 为假时只列开着的。
func (s *Service) ListWatchGroups(ctx context.Context, includeClosed bool) ([]WatchGroupView, error) {
	groups, err := s.repo.ListWatchGroups(ctx, includeClosed)
	if err != nil {
		return nil, err
	}
	members, err := s.repo.CurrentWatchMembers(ctx, 0)
	if err != nil {
		return nil, err
	}
	baits, err := s.repo.AllWatchBaits(ctx)
	if err != nil {
		return nil, err
	}
	count := map[int64]int{}
	for _, m := range members {
		if m.GroupID != nil {
			count[*m.GroupID]++
		}
	}
	byGroup := map[int64][]WatchBaitView{}
	for _, b := range baits {
		v := WatchBaitView{RealHost: b.RealHost, BaitHost: b.BaitHost}
		if b.BaitPort != nil {
			v.BaitPort = *b.BaitPort
		}
		byGroup[b.GroupID] = append(byGroup[b.GroupID], v)
	}
	out := make([]WatchGroupView, 0, len(groups))
	for _, g := range groups {
		out = append(out, watchGroupView(g, count[g.ID], byGroup[g.ID]))
	}
	return out, nil
}

func watchGroupView(g model.WatchGroup, members int, baits []WatchBaitView) WatchGroupView {
	if baits == nil {
		baits = []WatchBaitView{}
	}
	return WatchGroupView{ID: g.ID, Name: g.Name, Note: g.Note, Closed: g.ClosedAt != nil, CreatedAt: g.CreatedAt, Members: members, Baits: baits}
}

// normalizeWatchGroup 校验并整理名称与备注。
func normalizeWatchGroup(in WatchGroupInput) (WatchGroupInput, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Note = strings.TrimSpace(in.Note)
	bad := map[string]string{}
	if n := len([]rune(in.Name)); n == 0 || n > watchNameMax {
		bad["name"] = "名称 1 到 40 个字"
	}
	if len([]rune(in.Note)) > watchNoteMax {
		bad["note"] = "备注最多 200 个字"
	}
	if len(bad) > 0 {
		return in, errs.Invalid(bad)
	}
	return in, nil
}

// mapWatchErr 把 repo 的哨兵翻成接口错误。
func mapWatchErr(err error) error {
	switch {
	case errors.Is(err, repo.ErrWatchGroupNotFound):
		return errs.New(errs.NotFound)
	case errors.Is(err, repo.ErrWatchGroupNameUsed):
		return errs.Invalid(map[string]string{"name": "已经有同名的观察组"})
	}
	return err
}

// CreateWatchGroup 新建一个观察组（还没有成员和诱饵）。
func (s *Service) CreateWatchGroup(ctx context.Context, in WatchGroupInput) (WatchGroupView, error) {
	if s.tx == nil {
		return WatchGroupView{}, errs.New(errs.Unavailable)
	}
	in, err := normalizeWatchGroup(in)
	if err != nil {
		return WatchGroupView{}, err
	}
	var g model.WatchGroup
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		var e error
		g, e = s.createWatchGroupTx(ctx, in)
		return e
	})
	if err != nil {
		return WatchGroupView{}, mapWatchErr(err)
	}
	return watchGroupView(g, 0, nil), nil
}

// createWatchGroupTx 在事务里建组并写审计；开着的组超过上限时拒绝。
func (s *Service) createWatchGroupTx(ctx context.Context, in WatchGroupInput) (model.WatchGroup, error) {
	open, err := s.repo.ListWatchGroups(ctx, false)
	if err != nil {
		return model.WatchGroup{}, err
	}
	if len(open) >= watchGroupMax {
		return model.WatchGroup{}, errs.Invalid(map[string]string{"name": "开着的观察组已到 50 个，先关掉查完的组"})
	}
	g := model.WatchGroup{Name: in.Name, Note: in.Note, CreatedBy: actorID(ctx), UpdatedAt: s.clock()}
	if err := s.repo.CreateWatchGroup(ctx, &g); err != nil {
		return g, err
	}
	return g, s.audit.Write(ctx, s.watchAudit(ActionWatchGroupCreate, map[string]any{"group_id": g.ID, "name": g.Name}))
}

// watchAudit 组一条观察组审计事件（组 id 是整数，放在 Data 里）。
func (s *Service) watchAudit(action string, data map[string]any) auditsvc.Event {
	return auditsvc.Event{Action: action, ResourceType: "guard_watch_group", Data: data}
}

// UpdateWatchGroup 改观察组的名称与备注；关掉的组不能改。
func (s *Service) UpdateWatchGroup(ctx context.Context, id int64, in WatchGroupInput) error {
	if s.tx == nil {
		return errs.New(errs.Unavailable)
	}
	in, err := normalizeWatchGroup(in)
	if err != nil {
		return err
	}
	return mapWatchErr(s.tx.Do(ctx, func(ctx context.Context) error {
		g, err := s.openWatchGroup(ctx, id)
		if err != nil {
			return err
		}
		if err := s.repo.UpdateWatchGroup(ctx, g.ID, in.Name, in.Note, s.clock()); err != nil {
			return err
		}
		return s.audit.Write(ctx, s.watchAudit(ActionWatchGroupUpdate, map[string]any{"group_id": id, "name": in.Name, "old_name": g.Name}))
	}))
}

// openWatchGroup 锁住并读出一个开着的观察组；关掉的组按不存在处理。
func (s *Service) openWatchGroup(ctx context.Context, id int64) (model.WatchGroup, error) {
	g, err := s.repo.GetWatchGroupForUpdate(ctx, id)
	if err != nil {
		return g, err
	}
	if g.ClosedAt != nil {
		return g, errs.Invalid(map[string]string{"group_id": "这个观察组已经关掉了"})
	}
	return g, nil
}

// CloseWatchGroup 关掉一个观察组：组里还有订阅时拒绝（先放回、换组或升内鬼组）；诱饵配置一并删掉。
func (s *Service) CloseWatchGroup(ctx context.Context, id int64) error {
	if s.tx == nil {
		return errs.New(errs.Unavailable)
	}
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		g, err := s.openWatchGroup(ctx, id)
		if err != nil {
			return err
		}
		members, err := s.repo.CurrentWatchMembers(ctx, id)
		if err != nil {
			return err
		}
		if len(members) > 0 {
			return errs.Invalid(map[string]string{"group_id": "组里还有订阅，先放回、换组或升内鬼组再关"})
		}
		if err := s.repo.CloseWatchGroup(ctx, id, s.clock()); err != nil {
			return err
		}
		return s.audit.Write(ctx, s.watchAudit(ActionWatchGroupClose, map[string]any{"group_id": id, "name": g.Name}))
	})
	if err != nil {
		return mapWatchErr(err)
	}
	s.refreshWatch(ctx)
	return nil
}

// WatchBaitInput 是一条诱饵配置的输入：真地址（节点下发给用户的连接地址）换成诱饵地址，端口 0 表示不变。
type WatchBaitInput struct {
	RealHost string
	BaitHost string
	BaitPort int
}

// 主机名：字母数字与连字符组成的标签，用点连接（不校验顶级域，内网名也允许）。
var hostLabelRE = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?$`)

// validWatchHost 判断是不是合法的主机名或 IP 地址。
func validWatchHost(h string) bool {
	if h == "" || len(h) > watchHostMax {
		return false
	}
	if net.ParseIP(h) != nil {
		return true
	}
	for _, label := range strings.Split(strings.TrimSuffix(h, "."), ".") {
		if !hostLabelRE.MatchString(label) {
			return false
		}
	}
	return true
}

// normalizeWatchBaits 校验并整理一组诱饵：地址转小写去空白，真地址不能重复、不能等于诱饵地址。
func normalizeWatchBaits(in []WatchBaitInput) ([]WatchBaitInput, error) {
	if len(in) > watchBaitMax {
		return nil, errs.Invalid(map[string]string{"baits": "每组最多 100 条诱饵"})
	}
	seen := map[string]bool{}
	out := make([]WatchBaitInput, 0, len(in))
	for _, b := range in {
		b.RealHost = strings.ToLower(strings.TrimSpace(b.RealHost))
		b.BaitHost = strings.ToLower(strings.TrimSpace(b.BaitHost))
		switch {
		case !validWatchHost(b.RealHost):
			return nil, errs.Invalid(map[string]string{"baits": "真地址不是合法的域名或 IP：" + b.RealHost})
		case !validWatchHost(b.BaitHost):
			return nil, errs.Invalid(map[string]string{"baits": "诱饵地址不是合法的域名或 IP：" + b.BaitHost})
		case b.RealHost == b.BaitHost:
			return nil, errs.Invalid(map[string]string{"baits": "诱饵地址不能和真地址相同：" + b.RealHost})
		case b.BaitPort < 0 || b.BaitPort > 65535:
			return nil, errs.Invalid(map[string]string{"baits": "端口在 1 到 65535 之间，不改端口留空"})
		case seen[b.RealHost]:
			return nil, errs.Invalid(map[string]string{"baits": "真地址重复：" + b.RealHost})
		}
		seen[b.RealHost] = true
		out = append(out, b)
	}
	return out, nil
}

// SetWatchBaits 整组替换一个观察组的诱饵配置；提交后立即生效（组内订阅下次拉取拿到诱饵）。
func (s *Service) SetWatchBaits(ctx context.Context, id int64, in []WatchBaitInput) error {
	if s.tx == nil {
		return errs.New(errs.Unavailable)
	}
	baits, err := normalizeWatchBaits(in)
	if err != nil {
		return err
	}
	rows := make([]model.WatchBait, 0, len(baits))
	hosts := make([]string, 0, len(baits))
	for _, b := range baits {
		row := model.WatchBait{GroupID: id, RealHost: b.RealHost, BaitHost: b.BaitHost}
		if b.BaitPort > 0 {
			p := b.BaitPort
			row.BaitPort = &p
		}
		rows = append(rows, row)
		hosts = append(hosts, b.RealHost)
	}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if _, err := s.openWatchGroup(ctx, id); err != nil {
			return err
		}
		if err := s.repo.ReplaceWatchBaits(ctx, id, rows); err != nil {
			return err
		}
		// 只记真地址与条数，诱饵地址不进审计（审计可被更多管理员看到）
		return s.audit.Write(ctx, s.watchAudit(ActionWatchGroupBaits, map[string]any{"group_id": id, "real_hosts": hosts, "count": len(rows)}))
	})
	if err != nil {
		return mapWatchErr(err)
	}
	s.refreshWatch(ctx)
	return nil
}
