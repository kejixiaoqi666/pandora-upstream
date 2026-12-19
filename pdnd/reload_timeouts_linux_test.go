package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

// 交接各层的期限一层套一层（见 handoverWelcomeWithin）：里层先到点才能把「卡在哪」报出来，
// 外层先到点只会看到控制通道超时或 reload 超时。
func TestHandoverTimeoutsNest(t *testing.T) {
	const startup = 5 * time.Second // 新进程起内核、对快照摘要；生产成功的交接从暂存到建会 0.7–2.4 秒
	if handoverWelcomeWithin+startup > handoverControlTimeout {
		t.Fatalf("等 Welcome %s + 启动 %s 超过控制通道期限 %s", handoverWelcomeWithin, startup, handoverControlTimeout)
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
