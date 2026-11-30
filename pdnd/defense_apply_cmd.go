package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/aegispanel/nodeagent/fwhelper"
)

// defenseApplyCommand 是 root 侧的内核层防御助手（pandora-native-defense.service 的 ExecStart，
// 由 pandora-native-defense.path 在规则文件变化时、pandora-native-defense.timer 每分钟触发）。
// 它只读固定位置的规则文件，校验后一次事务替换 nft 表 pandora_defense；不收参数，不联网。
func defenseApplyCommand(args []string, geteuid func() int, stdout io.Writer) error {
	if len(args) != 0 {
		return fmt.Errorf("defense-apply 不收参数: %s", strings.Join(args, " "))
	}
	if geteuid() != 0 {
		return errors.New("defense-apply 只能以 root 运行（由 pandora-native-defense.service 触发）")
	}
	bin := fwhelper.FindNft()
	if bin == "" {
		return errors.New("本机没有 nft（/usr/sbin/nft）")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	h := fwhelper.NewHelper(fwhelper.ExecRunner{Bin: bin})
	if err := h.Run(ctx); err != nil {
		return err
	}
	st, err := os.ReadFile(h.StatusFile)
	if errors.Is(err, os.ErrNotExist) {
		// 节点没启用内核层（没有规则文件、也没有状态）时 Run 静默退出，这里也不报错，免得定时器每分钟让单元失败
		return nil
	}
	if err != nil {
		return err
	}
	_, err = stdout.Write(st)
	return err
}
