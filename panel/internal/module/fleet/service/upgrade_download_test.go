package service

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// fakeServers 是只给下载地址的 Servers 桩（其余方法不该被调到）。
type fakeServers struct{ base string }

func (fakeServers) UpgradeServers(context.Context, []uuid.UUID) ([]UpgradeServer, error) {
	panic("不该调")
}
func (fakeServers) RolloutInstances(context.Context) ([]RolloutInstance, error) { panic("不该调") }
func (fakeServers) RetiredInstances(context.Context, []uuid.UUID) (map[uuid.UUID]bool, error) {
	panic("不该调")
}
func (fakeServers) UpgradeSessions(uuid.UUID) []SessionUpgradeInfo        { panic("不该调") }
func (fakeServers) SendUpgrade(uuid.UUID, uuid.UUID, UpgradeCommand) bool { panic("不该调") }
func (fakeServers) ServerChanged(context.Context, uuid.UUID)              { panic("不该调") }
func (f fakeServers) InstallBaseURL(context.Context) string               { return f.base }

func TestPdndDownloadBase(t *testing.T) {
	s := &Service{}
	s.pdnd.origin = "https://panel.example.test"
	if got := s.pdndDownloadBase(context.Background()); got != "https://panel.example.test" {
		t.Fatalf("没装配 node 时回落配置的 public_base_url，got %q", got)
	}
	s.UseServers(fakeServers{base: "https://comm.example.test:8443"})
	if got := s.pdndDownloadBase(context.Background()); got != "https://comm.example.test:8443" {
		t.Fatalf("node 给了安装地址（通信域名或安装目标）就用它，got %q", got)
	}
	s.UseServers(fakeServers{})
	if got := s.pdndDownloadBase(context.Background()); got != "https://panel.example.test" {
		t.Fatalf("node 给空串时回落配置值，got %q", got)
	}
}
