package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 并发闸：两个名额都占着时，排队超过 imgWait 回 503；放出一个名额后照常处理。
func TestProcessImageGate(t *testing.T) {
	s := &Service{imgSlots: make(chan struct{}, decodeSlots), imgWait: 30 * time.Millisecond}
	for i := 0; i < decodeSlots; i++ {
		s.imgSlots <- struct{}{}
	}
	start := time.Now()
	if _, err := s.processImage(context.Background(), []byte("x")); !errors.Is(err, ErrImageBusy) {
		t.Fatalf("名额满时应回 ErrImageBusy，得 %v", err)
	}
	if d := time.Since(start); d < 30*time.Millisecond {
		t.Fatalf("应等满 imgWait 再放弃，只等了 %v", d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.processImage(ctx, []byte("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("请求已取消应直接返回，得 %v", err)
	}
	<-s.imgSlots
	if _, err := s.processImage(context.Background(), []byte("x")); errors.Is(err, ErrImageBusy) {
		t.Fatal("放出名额后不该再回 503")
	}
	if len(s.imgSlots) != decodeSlots-1 {
		t.Fatalf("处理完应归还名额，现占 %d", len(s.imgSlots))
	}
}

// 拒收日志只有字节数与原因：不带内容。
func TestProcessImageRejectLogHasNoContent(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	ctx := plog.With(context.Background(), zap.New(core))
	s := &Service{imgSlots: make(chan struct{}, decodeSlots), imgWait: time.Second}
	raw := []byte("<svg onload=alert(1)>SECRET-CONTENT-31.2304N</svg>")
	if _, err := s.processImage(ctx, raw); err == nil {
		t.Fatal("应拒收")
	}
	if logs.Len() != 1 {
		t.Fatalf("应记一条，得 %d", logs.Len())
	}
	e := logs.All()[0]
	if e.ContextMap()["bytes"] != int64(len(raw)) {
		t.Fatalf("应记字节数：%v", e.ContextMap())
	}
	if all := fmt.Sprint(e.Message, e.ContextMap()); strings.Contains(all, "SECRET") || strings.Contains(all, "svg") {
		t.Fatalf("日志带了内容：%s", all)
	}
}
