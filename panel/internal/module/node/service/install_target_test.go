package service

import (
	"context"
	"testing"
)

// 后台设了通信域名：安装命令的下载地址跟它走，gRPC 主机与端口不变（通信域名可能走 CDN 代理，代理连不了 gRPC）。
func TestInstallTargetCommURLOnlyChangesDownloadBase(t *testing.T) {
	s := &Service{}
	s.enroll.install = InstallTarget{BaseURL: "https://panel.example.test", Host: "grpc.example.test", Port: 9443}
	ctx := context.Background()

	if got := s.installTarget(ctx); got != s.enroll.install {
		t.Fatalf("没接通信域名时不该变：%+v", got)
	}
	s.enroll.comm = func(context.Context) string { return "https://node.example.test" }
	got := s.installTarget(ctx)
	if got.BaseURL != "https://node.example.test" || got.Host != "grpc.example.test" || got.Port != 9443 {
		t.Fatalf("通信域名只改下载地址：%+v", got)
	}
	s.enroll.comm = func(context.Context) string { return "" }
	if got := s.installTarget(ctx); got != s.enroll.install {
		t.Fatalf("通信域名为空时回到配置值：%+v", got)
	}
}
