package service

import (
	"encoding/json"
	"testing"
	"time"
)

func TestGatewayHistoryValidation(t *testing.T) {
	now := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	requestID := "018F1234-5678-7ABC-8DEF-0123456789AB"
	good := GatewayImportRow{Source: "legacy", SourceID: "legacy:request:1", RequestID: &requestID, Kind: "request", At: now, Summary: "旧记录", Evidence: json.RawMessage(`{"status":200}`)}
	canonical, _, err := canonicalGatewayRow(good, now)
	if err != nil || canonical.RequestID == nil || *canonical.RequestID != "018f1234-5678-7abc-8def-0123456789ab" {
		t.Fatalf("合法 request_id 应归一化，row=%+v err=%v", canonical, err)
	}
	badRequestID := good
	invalidID := "018f1234-5678-7abc-8def-0123456789a"
	badRequestID.RequestID = &invalidID
	if _, _, err := canonicalGatewayRow(badRequestID, now); err == nil {
		t.Fatal("非法 request_id 应拒绝")
	}
	for _, field := range []string{"source", "kind", "source_id", "time", "secret", "trailing"} {
		row := good
		switch field {
		case "source":
			row.Source = "another"
		case "kind":
			row.Kind = "bill"
		case "source_id":
			row.SourceID = "legacy:alert:1"
		case "time":
			row.At = now.Add(time.Hour)
		case "secret":
			row.Evidence = json.RawMessage(`{"nested":{"token":"not-allowed"}}`)
		case "trailing":
			row.Evidence = json.RawMessage(`{} {}`)
		}
		if _, _, err := canonicalGatewayRow(row, now); err == nil {
			t.Fatalf("应拒绝 %s", field)
		}
	}
	for ip, want := range map[string]string{"127.4.5.6": "loopback", "::1": "loopback", "::ffff:127.0.0.1": "loopback", "10.1.2.3": "private", "": "unknown", "198.51.100.7": "recorded"} {
		if got := SourceQuality(ip); got != want {
			t.Errorf("%s: %s != %s", ip, got, want)
		}
	}
}

// 固定改前版本参与 SHA256 的字节，不从当前结构反推期望值。
const legacyGatewayJSON = `{"source":"legacy","source_id":"legacy:request:1","kind":"request","at":"2026-11-14T10:00:00Z","user_id":null,"ip":"198.51.100.7","summary":"旧记录","evidence":{"action":"allow","status":200}}`

func TestGatewayLegacyCanonicalBytes(t *testing.T) {
	const legacy = legacyGatewayJSON
	now := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	for _, raw := range []string{legacy, `{"request_id":null,` + legacy[1:]} {
		var row GatewayImportRow
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatal(err)
		}
		_, body, err := canonicalGatewayRow(row, now)
		if err != nil || string(body) != legacy {
			t.Fatalf("无编号旧归档的摘要输入被改变：%s，%v", body, err)
		}
	}
}

func TestLoopbackIPProfileCannotLinkAccounts(t *testing.T) {
	s := New(nil, nil, nil)
	s.UseBehavior(&fakeBehavior{}, fakeDir{}, nil)
	for _, ip := range []string{"127.0.0.1", "::1", "::ffff:127.0.0.1"} {
		if _, err := s.IPProfileOf(t.Context(), ip); err == nil {
			t.Fatal("回环不应关联账号")
		}
	}
}
