package main

import (
	"io"
	"strings"
	"testing"
)

func TestDefenseApplyRefusesArgsAndNonRoot(t *testing.T) {
	if err := defenseApplyCommand([]string{"/tmp/evil.nft"}, func() int { return 0 }, io.Discard); err == nil || !strings.Contains(err.Error(), "不收参数") {
		t.Fatalf("不该接受参数：%v", err)
	}
	if err := defenseApplyCommand(nil, func() int { return 1000 }, io.Discard); err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("非 root 必须拒绝：%v", err)
	}
}
