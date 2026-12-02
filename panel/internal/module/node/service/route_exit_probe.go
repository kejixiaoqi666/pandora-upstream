package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"syscall"
	"time"

	SS "github.com/sagernet/sing-shadowsocks2"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/pkg/safehttp"
)

const (
	routeExitProbeTimeout = 10 * time.Second
	routeExitProbeHost    = "cp.cloudflare.com"
)

// probeShadowsocksExit 经 shadowsocks 出口取 http://cp.cloudflare.com/generate_204，拿到 204 算通。
// 只连公网地址（safehttp.CheckDialAddr）：出口地址是后台填的，不让 worker 被拿去探内网。
func probeShadowsocksExit(ctx context.Context, o model.NodeOutbound) error {
	return probeShadowsocks(ctx, o, false)
}

func probeShadowsocks(ctx context.Context, o model.NodeOutbound, allowPrivate bool) error {
	var st struct {
		Server     string `json:"server"`
		ServerPort int    `json:"server_port"`
		Method     string `json:"method"`
		Password   string `json:"password"`
	}
	if err := json.Unmarshal([]byte(o.Settings), &st); err != nil {
		return fmt.Errorf("出口设置解码失败: %w", err)
	}
	if st.Server == "" || st.ServerPort <= 0 || st.ServerPort > 65535 {
		return errors.New("出口没填地址或端口")
	}
	ctx, cancel := context.WithTimeout(ctx, routeExitProbeTimeout)
	defer cancel()
	method, err := SS.CreateMethod(ctx, st.Method, SS.MethodOptions{Password: st.Password})
	if err != nil {
		return fmt.Errorf("加密方式不支持: %w", err)
	}
	d := &net.Dialer{}
	if !allowPrivate {
		d.Control = func(_, address string, _ syscall.RawConn) error { return safehttp.CheckDialAddr(address) }
	}
	raw, err := d.DialContext(ctx, "tcp", net.JoinHostPort(st.Server, strconv.Itoa(st.ServerPort)))
	if err != nil {
		return err
	}
	defer func() { _ = raw.Close() }()
	if dl, ok := ctx.Deadline(); ok {
		_ = raw.SetDeadline(dl)
	}
	conn, err := method.DialConn(raw, M.ParseSocksaddrHostPort(routeExitProbeHost, 80))
	if err != nil {
		return err
	}
	req := "GET /generate_204 HTTP/1.1\r\nHost: " + routeExitProbeHost + "\r\nConnection: close\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		return err
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return fmt.Errorf("经出口取测试页没有回应: %w", err)
	}
	if f := strings.Fields(line); len(f) < 2 || f[1] != "204" {
		return fmt.Errorf("经出口取测试页回了 %q", truncRunes(strings.TrimSpace(line), 40))
	}
	return nil
}
