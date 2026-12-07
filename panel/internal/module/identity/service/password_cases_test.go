package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 前端的本地预检（frontend/src/core/password.ts）对同一张表跑 vitest：两边对每一条给出同样的结论和文案，
// 注册页、找回密码、改密码的前端预检就不会拦下后端本来接受的口令（12-07：注册页曾只认英文字母）。
func TestValidatePasswordMatchesFrontendCases(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "frontend", "src", "core", "password-cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Password string  `json:"password"`
		Staff    bool    `json:"staff"`
		Want     *string `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("password-cases.json 是空的")
	}
	for _, c := range cases {
		err := validatePassword(c.Password, c.Staff)
		got := ""
		if err != nil {
			got = errs.As(err).Fields["password"]
		}
		want := ""
		if c.Want != nil {
			want = *c.Want
		}
		if got != want {
			t.Errorf("%q (staff=%v): 后端 %q，表里 %q", c.Password, c.Staff, got, want)
		}
	}
}
