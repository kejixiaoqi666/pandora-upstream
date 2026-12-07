package app

import (
	"bytes"
	"context"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/google/uuid"
)

func parseCSVExport(t *testing.T, w *httptest.ResponseRecorder) [][]string {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/csv") {
		t.Fatalf("Content-Type=%q, want text/csv", ct)
	}
	if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("Cache-Control=%q, want no-store", cc)
	}
	raw := w.Body.Bytes()
	bom := []byte{0xEF, 0xBB, 0xBF}
	if !bytes.HasPrefix(raw, bom) {
		t.Fatalf("CSV response missing UTF-8 BOM")
	}
	rows, err := csv.NewReader(bytes.NewReader(raw[len(bom):])).ReadAll()
	if err != nil {
		t.Fatalf("parse CSV: %v (raw=%q)", err, string(raw))
	}
	if len(rows) < 2 {
		t.Fatalf("expected header + data rows, got %d rows", len(rows))
	}
	return rows
}

func assertFormulaNeutralized(t *testing.T, label, cell string) {
	t.Helper()
	if cell == "" {
		return
	}
	switch cell[0] {
	case '=', '+', '-', '@', '\t', '\r':
		t.Fatalf("%s: unescaped formula cell %q", label, cell)
	}
}

func TestCSVExportsFormulaInjectionAndBoundsDeepHunt(t *testing.T) {
	s := newStack(t)
	tables := append(append([]string(nil), deepHuntWorkerTables...),
		"user_generation_jobs", "user_groups",
		"gift_card_redemptions", "gift_card_codes", "gift_card_batches", "gift_card_templates",
	)
	testkit.Truncate(t, s.db, tables...)
	_, adminTok := s.admin()

	// Create a user group with a formula-leading name.
	st, grpBody := s.api(s.adm, adminTok, http.MethodPost, "/v1/user-groups", `{"name":"@SUM(1+1)","description":"csv-test"}`)
	if st != http.StatusCreated && st != http.StatusOK {
		t.Fatalf("create user group: %d %s", st, grpBody)
	}
	grpResp := decode[struct {
		ID    string `json:"id"`
		Group struct {
			ID string `json:"id"`
		} `json:"group"`
	}](t, grpBody)
	groupID := grpResp.Group.ID
	if groupID == "" {
		groupID = grpResp.ID
	}
	if groupID == "" {
		t.Fatalf("missing group id: %s", grpBody)
	}

	// Create customer accounts whose emails begin with =, +, - (all valid RFC 5322 local-parts).
	formulaEmails := []string{"=1+1@example.test", "+1+1@example.test", "-1+1@example.test"}
	var formulaTok string
	var formulaUID string
	for idx, em := range formulaEmails {
		u, err := s.svc.identity.CreateUser(context.Background(), em, testPass)
		if err != nil {
			t.Fatalf("CreateUser %s: %v", em, err)
		}
		ip := "198.51.100." + string(rune('1'+idx))
		req := httptest.NewRequest(http.MethodPost, "/v1/auth/login",
			strings.NewReader(`{"email":"`+em+`","password":"`+testPass+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", `=CMD|' /C calc'!A0`)
		req.Header.Set("X-Real-IP", ip)
		req.RemoteAddr = ip + ":44000"
		w := httptest.NewRecorder()
		s.pub.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("login %s: %d %s", em, w.Code, w.Body.String())
		}
		loginResp := decode[struct {
			AccessToken string `json:"access_token"`
		}](t, w.Body.String())
		if idx == 0 {
			formulaTok = loginResp.AccessToken
			formulaUID = u.ID.String()
		}
		s.exec(`UPDATE users SET user_group_id = ? WHERE id = ?`, groupID, u.ID)
	}

	// Trigger failed login with formula UA & target email so access-log.csv gets TargetUserEmail + UserAgent.
	failReq := httptest.NewRequest(http.MethodPost, "/v1/auth/login",
		strings.NewReader(`{"email":"=1+1@example.test","password":"WrongPassword123!"}`))
	failReq.Header.Set("Content-Type", "application/json")
	failReq.Header.Set("User-Agent", `+HYPERLINK("http://127.0.0.1","pwn")`)
	failReq.RemoteAddr = "198.51.100.99:44001"
	fw := httptest.NewRecorder()
	s.pub.ServeHTTP(fw, failReq)

	// Open a support ticket with formula subject so audit export exercises ResourceLabel + ActorEmail + Reason.
	st, ticketBody := s.api(s.pub, formulaTok, http.MethodPost, "/v1/support/tickets",
		`{"subject":"=HYPERLINK(\"http://127.0.0.1\",\"t\")","category":"billing","body":"用于验证审计导出单元格防公式注入的工单正文"}`)
	if st != http.StatusCreated && st != http.StatusOK {
		t.Fatalf("create ticket: %d %s", st, ticketBody)
	}

	// Admin suspends user with formula reason so audit export has a formula Reason cell too.
	st, banBody := s.api(s.adm, adminTok, http.MethodPost, "/v1/users/"+formulaUID+"/status",
		`{"status":"suspended","reason":"-1+1"}`)
	if st != http.StatusOK {
		t.Fatalf("disable user: %d %s", st, banBody)
	}
	// Re-enable and re-login (suspending revoked the prior session) for giftcard redeem below.
	st, _ = s.api(s.adm, adminTok, http.MethodPost, "/v1/users/"+formulaUID+"/status",
		`{"status":"active","reason":"@SUM(1+1)"}`)
	if st != http.StatusOK {
		t.Fatalf("re-enable user: %d", st)
	}
	st, reloginBody := s.do(s.pub, http.MethodPost, "/v1/auth/login",
		`{"email":"=1+1@example.test","password":"`+testPass+`"}`,
		map[string]string{"X-Real-IP": "198.51.100.88"})
	if st != http.StatusOK {
		t.Fatalf("re-login user: %d %s", st, reloginBody)
	}
	formulaTok = decode[struct {
		AccessToken string `json:"access_token"`
	}](t, reloginBody).AccessToken

	// Helper to hit admin CSV endpoint with optional token.
	getAdminCSV := func(token, method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if method == http.MethodPost {
			req.Header.Set("Idempotency-Key", uuid.NewString())
		}
		req.RemoteAddr = "127.0.0.1:44100"
		w := httptest.NewRecorder()
		s.adm.ServeHTTP(w, req)
		return w
	}

	// 1) GET /v1/users/bulk/export (users.csv) + limit clamp check
	t.Run("UsersBulkExportCSV", func(t *testing.T) {
		if w := getAdminCSV(formulaTok, http.MethodGet, "/v1/users/bulk/export"); w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
			t.Fatalf("customer accessed /v1/users/bulk/export: status=%d", w.Code)
		}
		w := getAdminCSV(adminTok, http.MethodGet, "/v1/users/bulk/export?limit=999999")
		rows := parseCSVExport(t, w)
		seenFormula := 0
		for _, r := range rows[1:] {
			for ci, cell := range r {
				assertFormulaNeutralized(t, "users.csv", cell)
				if ci == 0 && (cell == "'=1+1@example.test" || cell == "'+1+1@example.test" || cell == "'-1+1@example.test") {
					seenFormula++
					if r[2] != "'@SUM(1+1)" {
						t.Fatalf("users.csv group column = %q, want '@SUM(1+1)", r[2])
					}
				}
			}
		}
		if seenFormula != 3 {
			t.Fatalf("users.csv saw %d neutralized formula emails, want 3", seenFormula)
		}
	})

	// 2) GET /v1/users/bulk/generate/jobs/:id/result (generated-users.csv)
	t.Run("GeneratedUsersCSV", func(t *testing.T) {
		st, body := s.api(s.adm, adminTok, http.MethodPost, "/v1/users/bulk/generate",
			`{"count":3,"email_prefix":"csvgen","email_domain":"gen.example.test","reason":"csv-test"}`)
		if st != http.StatusAccepted && st != http.StatusCreated && st != http.StatusOK {
			t.Fatalf("submit generation: %d %s", st, body)
		}
		jobResp := decode[struct {
			ID string `json:"id"`
		}](t, body)
		jobID, err := uuid.Parse(jobResp.ID)
		if err != nil {
			t.Fatalf("parse job id %q: %v", jobResp.ID, err)
		}
		if err := s.svc.identity.RunGenerationJob(context.Background(), jobID); err != nil {
			t.Fatalf("RunGenerationJob: %v", err)
		}
		w := getAdminCSV(adminTok, http.MethodGet, "/v1/users/bulk/generate/jobs/"+jobID.String()+"/result")
		rows := parseCSVExport(t, w)
		if len(rows) != 4 {
			t.Fatalf("generated-users.csv rows=%d, want 4", len(rows))
		}
		for _, r := range rows[1:] {
			assertFormulaNeutralized(t, "generated-users.csv email", r[0])
			assertFormulaNeutralized(t, "generated-users.csv password", r[1])
			if len(r[1]) < 12 || r[1][0] < 'A' || r[1][0] > 'Z' {
				t.Fatalf("generated password does not start with safe uppercase ASCII letter: %q", r[1])
			}
		}
	})

	// 3) GET /v1/access-log/export (access-log.csv)
	t.Run("AccessLogExportCSV", func(t *testing.T) {
		w := getAdminCSV(adminTok, http.MethodGet, "/v1/access-log/export")
		rows := parseCSVExport(t, w)
		sawUA := false
		sawEmail := false
		for _, r := range rows[1:] {
			for _, cell := range r {
				assertFormulaNeutralized(t, "access-log.csv", cell)
			}
			if len(r) >= 11 {
				if strings.HasPrefix(r[10], "'=CMD") || strings.HasPrefix(r[10], "'+HYPERLINK") {
					sawUA = true
				}
				if r[7] == "'=1+1@example.test" || r[9] == "'=1+1@example.test" {
					sawEmail = true
				}
			}
		}
		if !sawUA || !sawEmail {
			t.Fatalf("access-log.csv missing expected neutralized cells: sawUA=%t sawEmail=%t rows=%d", sawUA, sawEmail, len(rows))
		}
	})

	// 4) GET /v1/audit/export (audit-*.csv — streaming keyset pagination)
	t.Run("AuditExportCSV", func(t *testing.T) {
		w := getAdminCSV(adminTok, http.MethodGet, "/v1/audit/export")
		rows := parseCSVExport(t, w)
		sawReason := false
		sawLabel := false
		for _, r := range rows[1:] {
			for _, cell := range r {
				assertFormulaNeutralized(t, "audit.csv", cell)
			}
			if len(r) >= 10 {
				if r[9] == "'-1+1" || r[9] == "'@SUM(1+1)" {
					sawReason = true
				}
				if strings.HasPrefix(r[6], "'=HYPERLINK") || r[6] == "'=1+1@example.test" {
					sawLabel = true
				}
			}
		}
		if !sawReason || !sawLabel {
			t.Fatalf("audit.csv missing expected neutralized cells: sawReason=%t sawLabel=%t", sawReason, sawLabel)
		}
	})

	// 5) POST /v1/gift-cards/batches/:id/export (gift-codes-*.csv, one-time)
	// 6) GET /v1/gift-cards/codes/report (gift-codes-report-*.csv)
	t.Run("GiftCardBatchAndReportCSV", func(t *testing.T) {
		st, tplBody := s.api(s.adm, adminTok, http.MethodPost, "/v1/gift-cards",
			`{"name":"=SUM(1+1)","type":"general","status":"active","rewards":{"balance":500}}`)
		if st != http.StatusOK && st != http.StatusCreated {
			t.Fatalf("create giftcard template: %d %s", st, tplBody)
		}
		tplResp := decode[struct {
			Template struct {
				ID string `json:"id"`
			} `json:"template"`
		}](t, tplBody)

		st, genBody := s.api(s.adm, adminTok, http.MethodPost, "/v1/gift-cards/"+tplResp.Template.ID+"/codes",
			`{"count":2,"prefix":"CSV"}`)
		if st != http.StatusOK && st != http.StatusCreated {
			t.Fatalf("generate codes: %d %s", st, genBody)
		}
		genResp := decode[struct {
			BatchID string   `json:"batch_id"`
			Sample  []string `json:"sample"`
		}](t, genBody)
		if genResp.BatchID == "" || len(genResp.Sample) == 0 {
			t.Fatalf("unexpected generate response: %s", genBody)
		}

		// Export batch CSV (first time succeeds; second time must return 409).
		w1 := getAdminCSV(adminTok, http.MethodPost, "/v1/gift-cards/batches/"+genResp.BatchID+"/export")
		batchRows := parseCSVExport(t, w1)
		if len(batchRows) != 3 {
			t.Fatalf("gift-codes.csv rows=%d, want 3", len(batchRows))
		}
		for _, r := range batchRows[1:] {
			for _, cell := range r {
				assertFormulaNeutralized(t, "gift-codes.csv", cell)
			}
			if r[3] != "'=SUM(1+1)" {
				t.Fatalf("gift-codes.csv template name = %q, want '=SUM(1+1)", r[3])
			}
		}
		w2 := getAdminCSV(adminTok, http.MethodPost, "/v1/gift-cards/batches/"+genResp.BatchID+"/export")
		if w2.Code != http.StatusConflict {
			t.Fatalf("second batch export status=%d, want 409 Conflict", w2.Code)
		}

		// Redeem one code with formula email, then verify gift-codes-report.csv escapes both TemplateName & UsedEmail.
		st, redeemBody := s.api(s.pub, formulaTok, http.MethodPost, "/v1/gift-cards/redeem",
			`{"code":"`+genResp.Sample[0]+`"}`)
		if st != http.StatusOK {
			t.Fatalf("redeem gift card: %d %s", st, redeemBody)
		}

		wr := getAdminCSV(adminTok, http.MethodGet, "/v1/gift-cards/codes/report?batch_id="+genResp.BatchID)
		repRows := parseCSVExport(t, wr)
		sawUsedEmail := false
		for _, r := range repRows[1:] {
			for _, cell := range r {
				assertFormulaNeutralized(t, "gift-codes-report.csv", cell)
			}
			if r[2] != "'=SUM(1+1)" {
				t.Fatalf("gift-codes-report.csv template = %q, want '=SUM(1+1)", r[2])
			}
			if r[6] == "'=1+1@example.test" {
				sawUsedEmail = true
			}
		}
		if !sawUsedEmail {
			t.Fatalf("gift-codes-report.csv missing neutralized used_email '=1+1@example.test")
		}
	})
}
