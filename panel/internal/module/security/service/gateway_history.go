package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
)

const (
	gatewayAAD            = "guard.gateway_history.v1"
	ActionGatewayImport   = "security.gateway_imported"
	ActionGatewayRollback = "security.gateway_rollback"
)

var gatewayID = regexp.MustCompile(`^legacy:[a-z_]+:[0-9]{1,20}$`)
var gatewayKinds = map[string]bool{"request": true, "alert": true, "case": true, "snapshot": true, "case_event": true, "verdict": true, "rule_hit": true, "token_history": true, "daily": true}
var gatewayAnonymousKinds = map[string]bool{"": true, "all": true, "loopback": true, "private": true, "unknown": true, "identity_unknown": true}

// GatewayImportRow 是运维离线导入的白名单字段；不接收原始请求、明文令牌或其他机场。
type GatewayImportRow struct {
	Source    string          `json:"source"`
	SourceID  string          `json:"source_id"`
	RequestID *string         `json:"request_id,omitempty"` // 无编号时不改变旧版参与 SHA256 的 JSON。
	Kind      string          `json:"kind"`
	At        time.Time       `json:"at"`
	UserID    *uuid.UUID      `json:"user_id"`
	IP        string          `json:"ip"`
	Summary   string          `json:"summary"`
	Evidence  json.RawMessage `json:"evidence"`
}

// GatewayImportResult 的批次只属于这次新增的记录，重复导入不会接管旧批次。
type GatewayImportResult struct {
	BatchID  uuid.UUID `json:"batch_id"`
	Added    int64     `json:"added"`
	Existing int64     `json:"existing"`
}

// SourceQuality 只描述地址是否可当公网来源，回环不等于可信运维。
func SourceQuality(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return "unknown"
	}
	a = a.Unmap()
	if a.IsLoopback() {
		return "loopback"
	}
	if a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsUnspecified() || a.IsMulticast() {
		return "private"
	}
	return "recorded"
}

func canonicalGatewayRow(in GatewayImportRow, now time.Time) (GatewayImportRow, []byte, error) {
	if in.Source != "legacy" || !gatewayID.MatchString(in.SourceID) || !gatewayKinds[in.Kind] || !strings.HasPrefix(in.SourceID, "legacy:"+in.Kind+":") {
		return in, nil, errors.New("历史来源、类型或编号不合法")
	}
	if in.At.IsZero() || in.At.Year() < 2000 || in.At.After(now.Add(time.Minute)) {
		return in, nil, errors.New("历史时间不合法")
	}
	in.At = in.At.UTC()
	if in.RequestID != nil {
		id := strings.TrimSpace(*in.RequestID)
		if !reqid.Valid(id) {
			return in, nil, errors.New("关联请求编号不合法")
		}
		id = strings.ToLower(id)
		in.RequestID = &id
	}
	if in.UserID != nil && *in.UserID == uuid.Nil {
		return in, nil, errors.New("历史账号编号不合法")
	}
	if in.IP != "" {
		a, err := netip.ParseAddr(in.IP)
		if err != nil {
			return in, nil, errors.New("历史来源地址不合法")
		}
		in.IP = a.Unmap().String()
	}
	in.Summary = strings.TrimSpace(in.Summary)
	if n := utf8.RuneCountInString(in.Summary); n < 1 || n > 500 {
		return in, nil, errors.New("历史摘要须为 1 到 500 字")
	}
	if len(in.Evidence) > 32768 {
		return in, nil, errors.New("历史证据过大")
	}
	var evidence map[string]any
	dec := json.NewDecoder(bytes.NewReader(in.Evidence))
	dec.UseNumber()
	if err := dec.Decode(&evidence); err != nil || evidence == nil {
		return in, nil, errors.New("历史证据必须是对象")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return in, nil, errors.New("历史证据只能包含一个对象")
	}
	// 只接收净化过的证据，禁止把上游请求头、路径、令牌库与账号密钥原样搬进来。
	if err := checkGatewayEvidence(evidence, 0); err != nil {
		return in, nil, err
	}
	canonical, err := json.Marshal(evidence)
	if err != nil {
		return in, nil, err
	}
	in.Evidence = canonical
	body, err := json.Marshal(in)
	return in, body, err
}

func checkGatewayEvidence(v any, depth int) error {
	if depth > 20 {
		return errors.New("历史证据嵌套过深")
	}
	switch x := v.(type) {
	case map[string]any:
		for k, w := range x {
			key := strings.ToLower(k)
			if strings.Contains(key, "token") || strings.Contains(key, "password") || strings.Contains(key, "secret") || strings.Contains(key, "cookie") || strings.Contains(key, "authorization") || key == "path" || key == "url" || key == "raw_json" || key == "req_meta" || key == "up_meta" {
				return errors.New("历史证据含禁止导入的敏感字段")
			}
			if err := checkGatewayEvidence(w, depth+1); err != nil {
				return err
			}
		}
	case []any:
		for _, w := range x {
			if err := checkGatewayEvidence(w, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// ImportGatewayHistory 一批最多 200 条，整批校验、串行写入；同源编号内容不同会拒绝，不覆盖证据。
// dry-run 在事务内只校验、读已存在摘要，不插入、不写审计。
func (s *Service) ImportGatewayHistory(ctx context.Context, batch uuid.UUID, input []GatewayImportRow, apply bool) (GatewayImportResult, error) {
	out := GatewayImportResult{BatchID: batch}
	if batch == uuid.Nil || len(input) == 0 || len(input) > 200 {
		return out, errs.Invalid(map[string]string{"rows": "每批 1 到 200 条，批次编号必填"})
	}
	if s.sealer == nil || s.tx == nil || s.dir == nil {
		return out, errors.New("历史导入依赖未就绪")
	}
	rows := make([]model.GatewayHistory, 0, len(input))
	ids := make([]string, 0, len(input))
	seen := map[string]bool{}
	users := []uuid.UUID{}
	for _, in := range input {
		r, body, err := canonicalGatewayRow(in, s.clock())
		if err != nil {
			return out, err
		}
		if seen[r.SourceID] {
			return out, errors.New("本批历史编号重复")
		}
		seen[r.SourceID] = true
		ids = append(ids, r.SourceID)
		if r.UserID != nil {
			users = append(users, *r.UserID)
		}
		sum := sha256.Sum256(body)
		sealed, err := s.sealer.Seal(r.Evidence, []byte(gatewayAAD+":"+r.SourceID))
		if err != nil {
			return out, err
		}
		rows = append(rows, model.GatewayHistory{SourceID: r.SourceID, BatchID: batch, Kind: r.Kind, At: r.At, RequestID: r.RequestID, UserID: r.UserID, IP: r.IP, SourceQuality: SourceQuality(r.IP), Summary: r.Summary, Evidence: sealed, SHA256: sum[:]})
	}
	if len(users) > 0 {
		known, err := s.dir.Emails(ctx, users)
		if err != nil {
			return out, err
		}
		for _, id := range users {
			if known[id] == "" {
				return out, errors.New("历史账号不存在，拒绝猜测归属")
			}
		}
	}
	err := s.inTx(ctx, func(ctx context.Context) error {
		if err := s.repo.LockGatewayImport(ctx); err != nil {
			return err
		}
		old, err := s.repo.GatewayHistoryHashes(ctx, ids)
		if err != nil {
			return err
		}
		hashes := map[string][]byte{}
		for _, r := range old {
			hashes[r.SourceID] = r.SHA256
		}
		fresh := []model.GatewayHistory{}
		for _, r := range rows {
			if hash, ok := hashes[r.SourceID]; ok {
				if !bytes.Equal(hash, r.SHA256) {
					return errs.Newf(errs.Conflict, "同源历史编号内容不同，未覆盖")
				}
				out.Existing++
			} else {
				fresh = append(fresh, r)
			}
		}
		out.Added = int64(len(fresh))
		if !apply || len(fresh) == 0 {
			return nil
		}
		if _, err := s.repo.InsertGatewayHistory(ctx, fresh); err != nil {
			return err
		}
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionGatewayImport, ResourceType: "guard_gateway_history", ResourceID: &batch, Data: map[string]any{"count": out.Added, "source": "legacy"}})
	})
	return out, err
}

// RollbackGatewayHistory 只撤回明确的导入批次，保留审计；不影响源库与实时记录。
func (s *Service) RollbackGatewayHistory(ctx context.Context, batch uuid.UUID) (int64, error) {
	if batch == uuid.Nil || s.tx == nil {
		return 0, errs.New(errs.ValidationFailed)
	}
	var n int64
	err := s.inTx(ctx, func(ctx context.Context) error {
		var err error
		n, err = s.repo.DeleteGatewayBatch(ctx, batch)
		if err != nil || n == 0 {
			return err
		}
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionGatewayRollback, ResourceType: "guard_gateway_history", ResourceID: &batch, Data: map[string]any{"count": n}})
	})
	return n, err
}

// GatewayHistoryRow 不含令牌；历史证据解封失败时整次读取失败，不能静默伪装成空证据。
type GatewayHistoryRow struct {
	SourceID                          string
	BatchID                           uuid.UUID
	RequestID                         *string
	Kind                              string
	At                                time.Time
	UserID                            *uuid.UUID
	Email, IP, SourceQuality, Summary string
	Evidence                          json.RawMessage
	SHA256                            string
}

// GatewayHistoryFilter 是后台归档筛选，不向入口暴露 repository 类型。
type GatewayHistoryFilter struct {
	Kind, IP, Anonymous string
	UserID              *uuid.UUID
	Limit, Offset       int
}

// GatewayHistorySummary 是整张归档表的来源与身份计数。
type GatewayHistorySummary struct {
	Total, Recorded, Loopback, Private, Unknown, Linked, Anonymous, Accounts int64
}

// GatewayHistoryList 是后台归档读取结果。
type GatewayHistoryList struct {
	Rows    []GatewayHistoryRow
	Total   int64
	Summary GatewayHistorySummary
}

// ListGatewayHistory 的上限在 service 再钉一次，CLI 与 HTTP 共享同一边界。
func (s *Service) ListGatewayHistory(ctx context.Context, f GatewayHistoryFilter) (GatewayHistoryList, error) {
	out := GatewayHistoryList{Rows: []GatewayHistoryRow{}}
	if f.Limit < 1 || f.Limit > 200 || f.Offset < 0 || (f.Kind != "" && !gatewayKinds[f.Kind]) || !gatewayAnonymousKinds[f.Anonymous] {
		return out, errs.New(errs.ValidationFailed)
	}
	if f.IP != "" {
		a, err := netip.ParseAddr(f.IP)
		if err != nil {
			return out, errs.Invalid(map[string]string{"ip": "地址格式不正确"})
		}
		f.IP = a.Unmap().String()
	}
	rows, total, err := s.repo.ListGatewayHistory(ctx, repo.GatewayHistoryFilter{Kind: f.Kind, IP: f.IP, Anonymous: f.Anonymous, UserID: f.UserID, Limit: f.Limit, Offset: f.Offset})
	if err != nil {
		return out, err
	}
	out.Total = total
	summary, err := s.repo.GatewayHistorySummary(ctx)
	if err != nil {
		return out, err
	}
	out.Summary = GatewayHistorySummary{Total: summary.Total, Recorded: summary.Recorded, Loopback: summary.Loopback, Private: summary.Private, Unknown: summary.Unknown, Linked: summary.Linked, Anonymous: summary.Anonymous, Accounts: summary.Accounts}
	if s.sealer == nil {
		return out, errors.New("历史证据封存器未就绪")
	}
	ids := []uuid.UUID{}
	for _, r := range rows {
		if r.UserID != nil {
			ids = append(ids, *r.UserID)
		}
	}
	emails, err := s.emailsForGateway(ctx, ids)
	if err != nil {
		return out, err
	}
	for _, r := range rows {
		plain, err := s.openGatewayEvidence(r)
		if err != nil {
			return out, err
		}
		email := ""
		if r.UserID != nil {
			email = emails[*r.UserID]
		}
		out.Rows = append(out.Rows, GatewayHistoryRow{SourceID: r.SourceID, BatchID: r.BatchID, RequestID: r.RequestID, Kind: r.Kind, At: r.At, UserID: r.UserID, Email: email, IP: r.IP, SourceQuality: r.SourceQuality, Summary: r.Summary, Evidence: plain, SHA256: hex.EncodeToString(r.SHA256)})
	}
	return out, nil
}

func (s *Service) openGatewayEvidence(r model.GatewayHistory) ([]byte, error) {
	plain, err := s.sealer.Open(r.Evidence, []byte(gatewayAAD+":"+r.SourceID))
	if err != nil {
		return nil, fmt.Errorf("历史证据解封失败: %w", err)
	}
	return plain, nil
}

func (s *Service) emailsForGateway(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	if len(ids) == 0 {
		return map[uuid.UUID]string{}, nil
	}
	if s.dir == nil {
		return nil, errors.New("账号目录未就绪")
	}
	return s.dir.Emails(ctx, ids)
}
