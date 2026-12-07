package outbound

import (
	"strings"
	"testing"
)

func TestHY3ConfigStrict(t *testing.T) {
	base := `{"server":"node.test","server_port":443,"password":"  literal credential  "`
	for _, extra := range []string{
		`,"server_port":443.5`,
		`,"unknown":true`,
		`,"mode":"masque"`,
		`,"caps":"portpool"`,
		`,"caps":"typo"`,
		`,"obfs":"salamander","obfs_password":"test"`,
		`,"obfs":"obfs2"`,
		`,"fec_group":8`,
		`,"certificate_sha256":"bad"`,
	} {
		if _, _, err := parseHY3Config([]byte(base + extra + `}`)); err == nil {
			t.Errorf("接受非法配置 %s", extra)
		}
	}
	_, opts, err := parseHY3Config([]byte(base + `,"caps":"fec","fec_group":8}`))
	if err != nil {
		t.Fatal(err)
	}
	if opts.Password != "  literal credential  " {
		t.Fatal("口令字节被裁剪")
	}
	if opts.TLS.InsecureSkipVerify {
		t.Fatal("默认跳过证书验证")
	}
	if opts.TLS.ServerName != "node.test" {
		t.Fatal("缺省 SNI 错误")
	}
	_, opts, err = parseHY3Config([]byte(base + `,"insecure":true,"certificate_sha256":"` + strings.Repeat("0", 64) + `"}`))
	if err != nil || opts.TLS.VerifyConnection == nil || !opts.TLS.SessionTicketsDisabled {
		t.Fatal("insecure 绕过钉扎")
	}
}
