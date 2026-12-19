package app

// pandora fleet：在面板机本机经运维套接字（ops_socket.go）看服务器、下发节点端在线升级与经通道退回。
// 不读配置、不连库：能不能做由连不连得上套接字决定（root 或面板账号），做的事都落在 serve 进程里。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/config"
	"github.com/spf13/cobra"
)

// exitFleetUnreachable 是 pandora fleet 连不上套接字时的退出码，与面板拒绝请求（1）分开：
// 面板没在跑或正在重启时是这个码，脚本据此等一等再试，而不是当成失败。
const exitFleetUnreachable = 4

// fleetDialError 标记「没连上套接字」，与连上之后的读写错误分开。
type fleetDialError struct{ err error }

func (e *fleetDialError) Error() string { return e.err.Error() }
func (e *fleetDialError) Unwrap() error { return e.err }

// fleetClient 经套接字调 serve；socket 是套接字文件的路径。
type fleetClient struct {
	socket string
	http   *http.Client
}

func newFleetClient(socket string) *fleetClient {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return &fleetClient{socket: socket, http: &http.Client{
		// 比 serve 的请求期限（缺省 25 秒）宽，期限由那边掐
		Timeout: 60 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				c, err := dialer.DialContext(ctx, "unix", socket)
				if err != nil {
					return nil, &fleetDialError{err: err}
				}
				return c, nil
			},
		},
	}}
}

// fleetErrorBody 是面板的错误信封（httpx.errorEnvelope）里这里用得上的几项。
type fleetErrorBody struct {
	Error struct {
		Code    string            `json:"code"`
		Message string            `json:"message"`
		Fields  map[string]string `json:"fields"`
	} `json:"error"`
}

// do 发一次请求，返回 2xx 的响应体；body 为 nil 不带请求体。
func (fc *fleetClient) do(ctx context.Context, method, path string, body any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	// 主机名只是占位：连接走套接字
	req, err := http.NewRequestWithContext(ctx, method, "http://pandora"+path, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := fc.http.Do(req)
	if err != nil {
		var dialErr *fleetDialError
		if errors.As(err, &dialErr) {
			return nil, &exitCodeError{code: exitFleetUnreachable, msg: fmt.Sprintf(
				"连不上本机运维套接字 %s：面板没在跑或正在重启，或者这台机器的服务单元没开这个入口；要用 root 或面板账号跑（%v）",
				fc.socket, dialErr.err)}
		}
		return nil, fmt.Errorf("请求面板: %w", err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("读面板的响应: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		var eb fleetErrorBody
		if json.Unmarshal(out, &eb) == nil && eb.Error.Code != "" {
			msg := fmt.Sprintf("面板拒绝（%d %s）：%s", resp.StatusCode, eb.Error.Code, eb.Error.Message)
			for k, v := range eb.Error.Fields {
				msg += fmt.Sprintf("；%s：%s", k, v)
			}
			return nil, errors.New(msg)
		}
		return nil, fmt.Errorf("面板回了 %d", resp.StatusCode)
	}
	return out, nil
}

// fleetServers 是 GET /v1/servers 的响应里这里要打出来的几项（node handler 的 serversResponse）。
type fleetServers struct {
	Servers []struct {
		ID               string  `json:"id"`
		Name             string  `json:"name"`
		HeartbeatOnline  bool    `json:"heartbeat_online"`
		AgentVersion     *string `json:"agent_version"`
		BinarySHA256     *string `json:"binary_sha256"`
		ServingNodeCount int     `json:"serving_node_count"`
		ActiveNodeCount  int     `json:"active_node_count"`
		Upgrade          struct {
			Available     bool    `json:"available"`
			AutoDeferred  bool    `json:"auto_deferred"`
			TargetVersion *string `json:"target_version"`
			Reason        *string `json:"reason"`
		} `json:"upgrade"`
		LastUpgrade *struct {
			Status        string  `json:"status"`
			TargetVersion string  `json:"target_version"`
			ReasonCode    *string `json:"reason_code"`
		} `json:"last_upgrade"`
	} `json:"servers"`
}

// fleetBatch 是升级与退回的响应（fleet handler 的 serverUpgradeResponse）。
type fleetBatch struct {
	TargetVersion string `json:"target_version"`
	Results       []struct {
		ServerID string  `json:"server_id"`
		OK       bool    `json:"ok"`
		Reason   *string `json:"reason"`
	} `json:"results"`
}

// fleetRequest 是升级与退回的请求体；没给机器就不带 instance_ids（显式的空名单面板会拒）。
type fleetRequest struct {
	ServerIDs   []string `json:"server_ids"`
	InstanceIDs []string `json:"instance_ids,omitempty"`
}

// tsvField 把一项写成制表符分列里的一格：空值写 -，名字里的制表符与换行换成空格（一行一条、按制表符切不会错位）。
func tsvField(v string) string {
	v = strings.NewReplacer("\t", " ", "\n", " ", "\r", " ").Replace(v)
	if v == "" {
		return "-"
	}
	return v
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// writeTSV 写一行，各格经 tsvField。
func writeTSV(w io.Writer, fields ...string) error {
	for i, f := range fields {
		fields[i] = tsvField(f)
	}
	_, err := fmt.Fprintln(w, strings.Join(fields, "\t"))
	return err
}

func newFleetCmd() *cobra.Command {
	var socket string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "fleet",
		Short: "在面板机本机看服务器、下发节点端在线升级与经通道退回、撤回版本、看与改节点端收敛（servers、upgrade、revert、withdraw、rollout）",
		Long: "经本机运维套接字调正在跑的面板（pandora-serve），不用后台账号：连得上套接字的只有 root 与面板账号。\n" +
			"发起的升级与退回在审计里记成系统。\n" +
			"输出缺省是制表符分列、一行一条、没有表头，空值写 -；--json 原样打出面板的响应。\n" +
			"退出码：0 请求做完了（每台的结果看输出），1 面板拒绝或出错，4 连不上套接字（面板没在跑或正在重启）。",
	}
	cmd.PersistentFlags().StringVar(&socket, "socket", config.DefaultOpsSocket, "本机运维套接字的路径")
	cmd.PersistentFlags().BoolVar(&asJSON, "json", false, "原样打出面板的 JSON 响应")

	servers := &cobra.Command{
		Use:   "servers",
		Short: "列出服务器：能不能升、最近一次升级的结局",
		Long: "各列：服务器 id、名称、online|offline、主机器的节点端版本、在跑的节点数、启用的节点数、\n" +
			"available、deferred（自动升级暂缓）或不能升的原因码、可升到的版本、最近一次升级的状态、它的原因码、它的目标版本、主机器的二进制摘要。",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			body, err := newFleetClient(socket).do(c.Context(), http.MethodGet, "/v1/servers", nil)
			if err != nil {
				return err
			}
			out := c.OutOrStdout()
			if asJSON {
				_, err := fmt.Fprintln(out, strings.TrimSpace(string(body)))
				return err
			}
			var list fleetServers
			if err := json.Unmarshal(body, &list); err != nil {
				return fmt.Errorf("解析面板的响应: %w", err)
			}
			for _, s := range list.Servers {
				online, upgrade := "offline", deref(s.Upgrade.Reason)
				if s.HeartbeatOnline {
					online = "online"
				}
				if s.Upgrade.Available && s.Upgrade.AutoDeferred {
					upgrade = "deferred"
				} else if s.Upgrade.Available {
					upgrade = "available"
				}
				var lastStatus, lastReason, lastTarget string
				if s.LastUpgrade != nil {
					lastStatus, lastReason, lastTarget = s.LastUpgrade.Status, deref(s.LastUpgrade.ReasonCode), s.LastUpgrade.TargetVersion
				}
				if err := writeTSV(out, s.ID, s.Name, online, deref(s.AgentVersion),
					strconv.Itoa(s.ServingNodeCount), strconv.Itoa(s.ActiveNodeCount),
					upgrade, deref(s.Upgrade.TargetVersion), lastStatus, lastReason, lastTarget, deref(s.BinarySHA256)); err != nil {
					return err
				}
			}
			return nil
		},
	}

	cmd.AddCommand(servers,
		&cobra.Command{Use: "withdraw <节点版本号>", Short: "停止该版本的新下载与升级下发，不中断在途任务，不回滚", Args: cobra.ExactArgs(1), RunE: func(c *cobra.Command, args []string) error {
			body, err := newFleetClient(socket).do(c.Context(), http.MethodPost, "/v1/servers/withdraw", map[string]string{"version": args[0]})
			if err != nil {
				return err
			}
			if asJSON {
				_, err = fmt.Fprintln(c.OutOrStdout(), strings.TrimSpace(string(body)))
			} else {
				_, err = fmt.Fprintln(c.OutOrStdout(), args[0])
			}
			return err
		}},
		newFleetBatchCmd(&socket, &asJSON, "upgrade", "/v1/servers/upgrade",
			"让所列服务器在线升级到面板发布包里的节点端（--instance 只升其中这几台机器）"),
		newFleetBatchCmd(&socket, &asJSON, "revert", "/v1/servers/revert",
			"经通道让所列服务器装回上一次在线升级之前的那一版（--instance 只退其中这几台机器）"),
		newFleetRolloutCmd(&socket, &asJSON),
	)
	return cmd
}

// newFleetBatchCmd 是 upgrade 与 revert：请求、响应、输出都一样，只差路径。
func newFleetBatchCmd(socket *string, asJSON *bool, use, path, short string) *cobra.Command {
	var instances []string
	c := &cobra.Command{
		Use:   use + " <服务器 id>...",
		Short: short,
		Long: "各列：服务器 id、sent（已下发）或没下发的原因码、目标版本（退回时各台不同，写 -）。\n" +
			"已下发不等于装好了：结局用 pandora fleet servers 看最近一次升级的状态。",
		Args: cobra.MinimumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			body, err := newFleetClient(*socket).do(c.Context(), http.MethodPost, path, fleetRequest{ServerIDs: args, InstanceIDs: instances})
			if err != nil {
				return err
			}
			out := c.OutOrStdout()
			if *asJSON {
				_, err := fmt.Fprintln(out, strings.TrimSpace(string(body)))
				return err
			}
			var batch fleetBatch
			if err := json.Unmarshal(body, &batch); err != nil {
				return fmt.Errorf("解析面板的响应: %w", err)
			}
			for _, r := range batch.Results {
				state := "sent"
				if !r.OK {
					// 没下发却没给原因码：不写成 -，免得被当成空值放过
					if state = deref(r.Reason); state == "" {
						state = "unknown"
					}
				}
				if err := writeTSV(out, r.ServerID, state, batch.TargetVersion); err != nil {
					return err
				}
			}
			return nil
		},
	}
	c.Flags().StringArrayVar(&instances, "instance", nil, "只对这台机器做（机器 id，可重复给）")
	return c
}
