package node

import "testing"

func TestParseRoutingPreservesAbsentAndExplicitEmpty(t *testing.T) {
	if got, err := parseRouting(map[string]any{}, nil); err != nil || got != nil {
		t.Fatalf("absent routing = %#v, %v", got, err)
	}
	got, err := parseRouting(map[string]any{"outbounds": []any{}, "routes": []any{}}, nil)
	if err != nil || got == nil {
		t.Fatalf("explicit empty routing = %#v, %v", got, err)
	}
}

func TestParseRoutingRejectsMalformedEntries(t *testing.T) {
	for _, cfg := range []map[string]any{
		{"outbounds": "not-array"},
		{"outbounds": []any{"not-object"}},
		{"outbounds": []any{map[string]any{"tag": "x"}}},
		{"routes": []any{map[string]any{"outbound": "x", "matcher": "not-object"}}},
		{"final": 42},
		{"routes": []any{map[string]any{"outbound": "x", "audit": 0}}},
		{"routes": []any{map[string]any{"outbound": "x", "audit": -3}}},
		{"routes": []any{map[string]any{"outbound": "x", "audit": "abc"}}},
	} {
		if _, err := parseRouting(cfg, nil); err == nil {
			t.Fatalf("malformed routing accepted: %#v", cfg)
		}
	}
}

func TestParseRoutingReadsAudit(t *testing.T) {
	got, err := parseRouting(map[string]any{"routes": []any{
		map[string]any{"outbound": "block", "audit": float64(12)},
		map[string]any{"outbound": "direct"},
	}}, nil)
	if err != nil || len(got.Routes) != 2 || got.Routes[0].Audit != 12 || got.Routes[1].Audit != 0 {
		t.Fatalf("audit 应读成审计编号、缺省为 0：%#v, %v", got, err)
	}
}
