package service

import (
	"context"
	"testing"
)

// InstallBaseURL 是 fleet 下发在线升级、渲染安装脚本用的下载地址：没装配接入时为空（fleet 回落配置的 public_base_url），
// 设了通信域名用它，通信域名为空用装配时的安装目标。
func TestInstallBaseURL(t *testing.T) {
	ctx := context.Background()
	s := &Service{}
	if got := s.InstallBaseURL(ctx); got != "" {
		t.Fatalf("没装配接入时应为空，got %q", got)
	}
	s.UseEnrollment(nil, InstallTarget{BaseURL: "https://panel.example.test"})
	s.enroll.comm = func(context.Context) string { return "https://comm.example.test:8443" }
	if got := s.InstallBaseURL(ctx); got != "https://comm.example.test:8443" {
		t.Fatalf("设了通信域名就用它，got %q", got)
	}
	s.enroll.comm = func(context.Context) string { return "" }
	if got := s.InstallBaseURL(ctx); got != "https://panel.example.test" {
		t.Fatalf("通信域名为空用安装目标，got %q", got)
	}
}
