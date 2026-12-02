package service

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
)

// 编号可由调用方重用。两边分别多取一行提示截断，不按命中数做笛卡尔配对。
const requestLookupLimit = 20

type RequestFetch struct {
	ID                                   uuid.UUID
	At                                   time.Time
	UserID, SubscriptionID, CredentialID *uuid.UUID
	UAFamily, Result                     string
	Format                               *string
	Ops                                  bool
}

type RequestGateway struct {
	SourceID, Kind string
	At             time.Time
	UserID         *uuid.UUID
	Action         *string
}

type RequestLookup struct {
	RequestID                string
	Gateway                  []RequestGateway
	Fetches                  []RequestFetch
	MoreGateway, MoreFetches bool
	Emails                   map[uuid.UUID]string
}

// LookupRequest 只查同一全号。查库、解封或账号目录失败时整次报错，不能伪装成没有匹配记录。
func (s *Service) LookupRequest(ctx context.Context, raw string) (RequestLookup, error) {
	var out RequestLookup
	id := strings.TrimSpace(raw)
	if !reqid.Valid(id) {
		return out, errs.Invalid(map[string]string{"request_id": "请输入带连字符的完整请求编号"})
	}
	if s.behavior == nil || s.sealer == nil {
		return out, errs.New(errs.Unavailable)
	}
	out.RequestID = strings.ToLower(id)
	gateway, err := s.repo.GatewayHistoryByRequestID(ctx, out.RequestID, requestLookupLimit+1)
	if err != nil {
		return out, err
	}
	fetches, err := s.behavior.FetchByRequestID(ctx, out.RequestID, requestLookupLimit+1)
	if err != nil {
		return out, err
	}
	out.MoreGateway = len(gateway) > requestLookupLimit
	out.MoreFetches = len(fetches) > requestLookupLimit
	out.Fetches = fetches[:min(len(fetches), requestLookupLimit)]
	ids := make([]uuid.UUID, 0, len(out.Fetches)+min(len(gateway), requestLookupLimit))
	for _, r := range gateway[:min(len(gateway), requestLookupLimit)] {
		plain, err := s.openGatewayEvidence(r)
		if err != nil {
			return out, err
		}
		action, err := recordedGatewayAction(plain)
		if err != nil {
			return out, err
		}
		out.Gateway = append(out.Gateway, RequestGateway{SourceID: r.SourceID, Kind: r.Kind, At: r.At, UserID: r.UserID, Action: action})
		if r.UserID != nil {
			ids = append(ids, *r.UserID)
		}
	}
	for _, r := range out.Fetches {
		if r.UserID != nil {
			ids = append(ids, *r.UserID)
		}
	}
	out.Emails, err = s.emailsForGateway(ctx, ids)
	return out, err
}

// 只回显归档明确记载的已知动作。不从 HTTP 状态、摘要、任意字符串或另一侧的拉取结果推断。
func recordedGatewayAction(plain []byte) (*string, error) {
	var record struct {
		Action json.RawMessage `json:"action"`
	}
	if err := json.Unmarshal(plain, &record); err != nil {
		return nil, err
	}
	var action string
	if json.Unmarshal(record.Action, &action) == nil {
		switch action {
		case "allow", "pass", "block", "deny", "observe", "challenge", "honeypot":
			return &action, nil
		}
	}
	return nil, nil
}
