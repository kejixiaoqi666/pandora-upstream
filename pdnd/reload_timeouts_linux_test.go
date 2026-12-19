package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

// 交接各层的期限一层套一层（见 handoverWithin）：里层先到点才能把「卡在哪」报出来，
// 外层先到点只会看到控制通道超时或 reload 超时。
func TestHandoverTimeoutsNest(t *testing.T) {
	if handoverWithin+handoverCommitMargin > handoverControlTimeout {
		t.Fatalf("新进程期限 %s + 提交余量 %s 超过控制通道期限 %s", handoverWithin, handoverCommitMargin, handoverControlTimeout)
	}
	if handoverControlTimeout >= reloadWait {
		t.Fatalf("控制通道期限 %s 不小于 reload 等待 %s", handoverControlTimeout, reloadWait)
	}
	const systemdDefault = 90 * time.Second // DefaultTimeoutStartSec，ExecReload 用它
	if reloadWait >= systemdDefault {
		t.Fatalf("reload 等待 %s 不小于 systemd 上限 %s", reloadWait, systemdDefault)
	}
	unit, err := os.ReadFile("release/pandora-native.service")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"TimeoutStartSec=", "TimeoutSec="} {
		if strings.Contains(string(unit), key) {
			t.Fatalf("主单元设了 %s，重新核对 reloadWait 与它的关系", key)
		}
	}
}
