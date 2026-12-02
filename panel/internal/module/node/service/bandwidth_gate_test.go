package service

import "testing"

func TestDocUsesBandwidthLimit(t *testing.T) {
	for doc, want := range map[string]bool{
		`{"server_port":443}`:                             false,
		`{"server_port":443,"bandwidth_limit_mbps":null}`: false,
		`{"server_port":443,"bandwidth_limit_mbps":300}`:  true,
		`不是 JSON`: false,
	} {
		if got := docUsesBandwidthLimit([]byte(doc)); got != want {
			t.Errorf("%s：得到 %v，期望 %v", doc, got, want)
		}
	}
}

func TestStripBandwidthLimit(t *testing.T) {
	in := []byte(`{"server_port":443,"bandwidth_limit_mbps":300}`)
	out, err := stripBandwidthLimit(in)
	if err != nil || docUsesBandwidthLimit(out) || string(out) != `{"server_port":443}` {
		t.Fatalf("去键结果 %s，err=%v", out, err)
	}
	if !docUsesBandwidthLimit(in) {
		t.Fatal("不应改入参")
	}
	if _, err := stripBandwidthLimit([]byte(`不是 JSON`)); err == nil {
		t.Fatal("解析不了应报错")
	}
}
