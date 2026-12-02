package service

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDocUsesAppProtocol(t *testing.T) {
	for doc, want := range map[string]bool{
		`{"routes":[{"outbound":"block","matcher":{"app_protocol":["bittorrent"]}}]}`:                                                  true,
		`{"routes":[{"outbound":"a","matcher":{"domain_suffix":["x"]}},{"outbound":"b","matcher":{"app_protocol":"tls","port":443}}]}`: true,
		`{"routes":[{"outbound":"a","matcher":{"geoip":["cn"]}}]}`:                                                                     false,
		`{"server_port":443}`: false,
		`not json`:            false,
	} {
		if got := docUsesAppProtocol([]byte(doc)); got != want {
			t.Errorf("%s → %v，要 %v", doc, got, want)
		}
	}
}

func TestMatcherAppProtocol(t *testing.T) {
	if _, _, err := matcherObject(json.RawMessage(`{"app_protocol":["TLS","quic","bittorrent"],"port":443}`)); err != nil {
		t.Fatalf("合法取值被拒：%v", err)
	}
	for _, bad := range []string{`{"app_protocol":["dns"]}`, `{"app_protocol":"ssh"}`, `{"app_protocol":[]}`} {
		_, _, err := matcherObject(json.RawMessage(bad))
		if err == nil {
			t.Errorf("%s 应被拒", bad)
		} else if bad != `{"app_protocol":[]}` && !strings.Contains(err.Error(), "app_protocol") {
			t.Errorf("%s 报错应点名 app_protocol：%v", bad, err)
		}
	}
}
