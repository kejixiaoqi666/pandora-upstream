package app

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	guardsvc "github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/google/uuid"
)

const requestLookupPath = "/v1/guard/request-lookup?request_id="

type lookupPage[T any] struct {
	Rows    []T  `json:"rows"`
	HasMore bool `json:"has_more"`
}

type lookupResponse struct {
	RequestID string `json:"request_id"`
	Gateway   lookupPage[struct {
		SourceID string     `json:"source_id"`
		At       time.Time  `json:"at"`
		Kind     string     `json:"kind"`
		Action   *string    `json:"action"`
		UserID   *uuid.UUID `json:"user_id"`
		Email    string     `json:"email"`
	}] `json:"gateway"`
	Fetches lookupPage[struct {
		ID             uuid.UUID  `json:"id"`
		At             time.Time  `json:"at"`
		UserID         *uuid.UUID `json:"user_id"`
		Email          string     `json:"email"`
		SubscriptionID *uuid.UUID `json:"subscription_id"`
		CredentialID   *uuid.UUID `json:"credential_id"`
		Family         string     `json:"ua_family"`
		Result         string     `json:"result"`
		Format         *string    `json:"format"`
		Ops            bool       `json:"ops"`
	}] `json:"fetches"`
}

// 从真实分销拉取与离线导入发起查询，不用模拟路由替代后台鉴权和订阅属主查询。
func checkRequestLookup(t *testing.T, s *stack, admin, id, other, archiveID string, source guardsvc.GatewayImportRow, sub, cred uuid.UUID, token string) {
	t.Helper()
	read := func(id string, ng, nf int) lookupResponse {
		t.Helper()
		code, body := s.api(s.adm, admin, http.MethodGet, requestLookupPath+id, "")
		if code != http.StatusOK {
			t.Fatalf("精确查询：期望 200，实际 %d", code)
		}
		for _, secret := range []string{token, "clash-verge/2.5.8", "private-agent/1.0"} {
			if strings.Contains(body, secret) {
				t.Fatal("响应中出现令牌或原始 UA")
			}
		}
		var r lookupResponse
		d := json.NewDecoder(strings.NewReader(body))
		d.DisallowUnknownFields()
		if err := d.Decode(&r); err != nil {
			t.Fatal(err)
		}
		if r.RequestID != strings.ToLower(id) || r.Gateway.Rows == nil || r.Fetches.Rows == nil || len(r.Gateway.Rows) != ng || len(r.Fetches.Rows) != nf {
			t.Fatalf("两来源条数：期望 %d/%d，实际 %d/%d", ng, nf, len(r.Gateway.Rows), len(r.Fetches.Rows))
		}
		return r
	}
	r := read(strings.ToUpper(id), 1, 1)
	g, f := r.Gateway.Rows[0], r.Fetches.Rows[0]
	if g.SourceID != source.SourceID || g.Action == nil || *g.Action != "allow" || g.Kind != "request" || g.UserID == nil || *g.UserID != *source.UserID || g.Email == "" || g.At.IsZero() || f.At.IsZero() || f.ID == uuid.Nil || f.UserID == nil || *f.UserID != *source.UserID || f.Email != g.Email || f.SubscriptionID == nil || *f.SubscriptionID != sub || f.CredentialID == nil || *f.CredentialID != cred || f.Ops || f.Family != "clash" || f.Result != "ok" || f.Format == nil || r.Fetches.HasMore || r.Gateway.HasMore {
		t.Fatal("网关处置或拉取份、凭据、属主、结果不符")
	}
	if read(other, 0, 1).Fetches.Rows[0].ID == f.ID {
		t.Fatal("同尾号串到同一条拉取")
	}
	read(archiveID, 1, 0)
	read(uuid.NewString(), 0, 0)
	for _, bad := range []string{"", id[len(id)-8:], strings.ReplaceAll(id, "-", ""), "not-a-uuid"} {
		code, _ := s.api(s.adm, admin, http.MethodGet, requestLookupPath+bad, "")
		if code != http.StatusUnprocessableEntity {
			t.Fatalf("无效编号返回 %d", code)
		}
	}
	second, customer := s.user()
	for _, bearer := range []string{"", customer} {
		if code, _ := s.api(s.adm, bearer, http.MethodGet, requestLookupPath+id, ""); code != http.StatusUnauthorized {
			t.Fatalf("未授权后台读取返回 %d", code)
		}
	}
	if code, _ := s.api(s.pub, customer, http.MethodGet, requestLookupPath+id, ""); code != http.StatusNotFound {
		t.Fatalf("用户端不应注册查询：%d", code)
	}
	// 重用完整编号但换归档账号；无凭据失败必须留空，不能从归档搬属主。一次运维拉取照列、带标记。
	dup := source
	dup.SourceID = "legacy:request:" + strconv.FormatInt(time.Now().UnixNano(), 10)
	dup.UserID = &second
	dup.Summary = "private-agent/1.0"
	dup.Evidence = json.RawMessage(`{"action":"private-agent/1.0","user_agent":"private-agent/1.0","status":200}`)
	if _, err := s.svc.security.ImportGatewayHistory(t.Context(), uuid.New(), []guardsvc.GatewayImportRow{dup}, true); err != nil {
		t.Fatal(err)
	}
	s.exec(`INSERT INTO subscription_fetch_log (request_id, ua_family, result) VALUES (?, 'other', 'not_found')`, id)
	s.exec(`INSERT INTO subscription_fetch_log (request_id, credential_id, subscription_id, ua_family, result, ops) VALUES (?, ?, ?, 'clash', 'expired', true)`, id, cred, sub)
	r = read(id, 2, 3)
	var independent, anonymous, ops bool
	for _, row := range r.Gateway.Rows {
		if row.SourceID == dup.SourceID {
			independent = row.UserID != nil && *row.UserID == second && row.Action == nil
		}
	}
	for _, row := range r.Fetches.Rows {
		switch row.Result {
		case "not_found":
			anonymous = row.UserID == nil && row.SubscriptionID == nil && row.CredentialID == nil && row.Email == "" && row.Format == nil
		case "expired":
			ops = row.Ops && row.UserID != nil && *row.UserID == *source.UserID
		}
	}
	if !independent || !anonymous || !ops {
		t.Fatal("同号多条的身份、未知处置或运维标记混淆")
	}
	read(other, 0, 1)

	// 各自截断，不能用另一侧的行数判断是否还有记录。坏封存只影响命中它的查询。
	many := uuid.NewString()
	batch := make([]guardsvc.GatewayImportRow, 0, 21)
	stamp := time.Now().UnixNano()
	for i := range 21 {
		v := source
		v.SourceID = "legacy:request:" + strconv.FormatInt(stamp+int64(i), 10)
		v.RequestID = &many
		v.At = source.At.Add(-time.Duration(i) * time.Second)
		batch = append(batch, v)
	}
	if _, err := s.svc.security.ImportGatewayHistory(t.Context(), uuid.New(), batch, true); err != nil {
		t.Fatal(err)
	}
	s.exec(`INSERT INTO subscription_fetch_log (request_id, ua_family, result) SELECT ?, 'other', 'not_found' FROM generate_series(1,20)`, many)
	r = read(many, 20, 20)
	if !r.Gateway.HasMore || r.Fetches.HasMore || r.Gateway.Rows[19].SourceID != batch[19].SourceID {
		t.Fatal("最新 20 条或独立截断标记错误")
	}
	s.exec(`INSERT INTO subscription_fetch_log (request_id, ua_family, result) VALUES (?, 'other','not_found')`, many)
	if !read(many, 20, 20).Fetches.HasMore {
		t.Fatal("没有标出更多拉取")
	}
	s.exec(`INSERT INTO guard_gateway_history (source_id,batch_id,request_id,kind,at,source_quality,summary,evidence,sha256) VALUES (?, ?, ?, 'request', now(), 'unknown', '封存损坏', decode('01','hex'), decode(repeat('00',32),'hex'))`, "legacy:request:"+strconv.FormatInt(time.Now().UnixNano(), 10), uuid.New(), other)
	if code, body := s.api(s.adm, admin, http.MethodGet, requestLookupPath+other, ""); code != http.StatusInternalServerError || strings.Contains(body, `"rows"`) {
		t.Fatalf("有拉取但归档无法解封时应整次报错：%d", code)
	}
	read(id, 2, 3)
}
