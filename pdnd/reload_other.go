//go:build !linux

package main

import (
	"context"
	"errors"
	"log/slog"
	"net"

	"github.com/aegispanel/nodeagent/kernel"
)

const inheritKey = "PANDORA_LISTENERS"

var errRetired = errors.New("已交接")
var errNoReload = errors.New("节点热升级仅支持 Linux")

type channel struct{}

func requestReload() error                                          { return errNoReload }
func inheritListeners() (*channel, error)                           { return nil, nil }
func (*channel) ready([]*tenant, *kernel.NativeCore) error          { return errNoReload }
func (*channel) activate(context.Context, *kernel.NativeCore) error { return errNoReload }
func recordHandoverFailure(error, bool)                             {}
func waitReload(ctx context.Context, _ upgradeEnv, _ *slog.Logger) net.Conn {
	<-ctx.Done()
	return nil
}
func replaceProcess(context.Context, []*tenant, *kernel.NativeCore, func(), net.Conn) error {
	return errNoReload
}
