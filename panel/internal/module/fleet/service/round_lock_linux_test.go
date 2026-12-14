package service

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestRoundEndBlocksBothJobWriters(t *testing.T) {
	root := t.TempDir()
	s := &Service{}
	s.UsePdndDist(filepath.Join(root, "pdnd-dist"), "https://panel.example.test")
	f, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	release, err := s.lockJobCreation()
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != syscall.EWOULDBLOCK {
		t.Fatalf("建任务期间应挡住收轮：%v", err)
	}
	release()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	ids := []uuid.UUID{uuid.New()}
	if _, err := s.RequestUpgrades(t.Context(), ids, nil); err == nil || errs.As(err).Code != errs.Unavailable {
		t.Fatalf("收轮期间升级应在读包之前被拒绝：%v", err)
	}
	if _, err := s.RequestReverts(t.Context(), ids, nil); err == nil || errs.As(err).Code != errs.Unavailable {
		t.Fatalf("收轮期间退回应在建任务前被拒绝：%v", err)
	}
}
