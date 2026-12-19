package app

// pandora fleet rollout：看与改节点端收敛（面板记一个目标版本，每分钟判定给谁发升级）。客户端、输出与退出码同 fleet_cmd.go。

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// fleetRollout 是 GET / PATCH /v1/servers/rollout 的响应里这里要打出来的几项（fleet handler 的 rolloutResponse）。
type fleetRollout struct {
	Mode   string `json:"mode"`
	Follow bool   `json:"follow"`
	Target *struct {
		Version string    `json:"version"`
		Serial  uint64    `json:"serial"`
		Since   time.Time `json:"since"`
	} `json:"target"`
	State    string  `json:"state"`
	Reason   *string `json:"reason"`
	Total    int     `json:"total"`
	OnTarget int     `json:"on_target"`
	Open     int     `json:"open"`
	Machines []struct {
		ServerID   string     `json:"server_id"`
		InstanceID string     `json:"instance_id"`
		ServerName string     `json:"server_name"`
		Decision   string     `json:"decision"`
		Reason     *string    `json:"reason"`
		Until      *time.Time `json:"until"`
	} `json:"machines"`
}

// waiting 是处置为 wait 的台数；attention 是要人处理的服务器 id（去重，按出现的先后）。
func (r fleetRollout) waiting() (n int) {
	for _, m := range r.Machines {
		if m.Decision == "wait" {
			n++
		}
	}
	return n
}

func (r fleetRollout) attention() []string {
	var ids []string
	seen := map[string]bool{}
	for _, m := range r.Machines {
		if m.Decision == "attention" && !seen[m.ServerID] {
			seen[m.ServerID] = true
			ids = append(ids, m.ServerID)
		}
	}
	return ids
}

// writeRolloutPorcelain 一行一个 KEY=VALUE，键与顺序是面板机上脚本的契约；值里的换行换成空格，没有的值留空。
func writeRolloutPorcelain(w io.Writer, r fleetRollout) error {
	version, serial := "", ""
	if r.Target != nil {
		version, serial = r.Target.Version, strconv.FormatUint(r.Target.Serial, 10)
	}
	oneLine := strings.NewReplacer("\n", " ", "\r", " ")
	for _, kv := range [][2]string{
		{"MODE", r.Mode}, {"FOLLOW", strconv.FormatBool(r.Follow)},
		{"TARGET_VERSION", version}, {"TARGET_SERIAL", serial},
		{"STATE", r.State}, {"REASON", deref(r.Reason)},
		{"TOTAL", strconv.Itoa(r.Total)}, {"ON_TARGET", strconv.Itoa(r.OnTarget)}, {"OPEN", strconv.Itoa(r.Open)},
		{"WAITING", strconv.Itoa(r.waiting())}, {"ATTENTION", strings.Join(r.attention(), ",")},
	} {
		if _, err := fmt.Fprintf(w, "%s=%s\n", kv[0], oneLine.Replace(kv[1])); err != nil {
			return err
		}
	}
	return nil
}

// writeRolloutStatus 打四行摘要，再给不在目标上的每台机器一行。
func writeRolloutStatus(w io.Writer, r fleetRollout) error {
	target := []string{"target", "", "", ""}
	if r.Target != nil {
		target = []string{"target", r.Target.Version, strconv.FormatUint(r.Target.Serial, 10), r.Target.Since.UTC().Format(time.RFC3339)}
	}
	for _, line := range [][]string{
		{"mode", r.Mode, "follow", strconv.FormatBool(r.Follow)},
		target,
		{"state", r.State, deref(r.Reason)},
		{"total", strconv.Itoa(r.Total), "on_target", strconv.Itoa(r.OnTarget), "open", strconv.Itoa(r.Open),
			"waiting", strconv.Itoa(r.waiting()), "attention", strconv.Itoa(len(r.attention()))},
	} {
		if err := writeTSV(w, line...); err != nil {
			return err
		}
	}
	for _, m := range r.Machines {
		if m.Decision == "on_target" {
			continue
		}
		until := ""
		if m.Until != nil {
			until = m.Until.UTC().Format(time.RFC3339)
		}
		if err := writeTSV(w, m.ServerName, m.Decision, deref(m.Reason), until, m.ServerID, m.InstanceID); err != nil {
			return err
		}
	}
	return nil
}

// printRollout 按 --json、--porcelain 或缺省格式打出一份现状（GET 与 PATCH 的响应同形）。
func printRollout(w io.Writer, body []byte, asJSON, porcelain bool) error {
	if asJSON {
		_, err := fmt.Fprintln(w, strings.TrimSpace(string(body)))
		return err
	}
	var r fleetRollout
	if err := json.Unmarshal(body, &r); err != nil {
		return fmt.Errorf("解析面板的响应: %w", err)
	}
	if porcelain {
		return writeRolloutPorcelain(w, r)
	}
	return writeRolloutStatus(w, r)
}

func newFleetRolloutCmd(socket *string, asJSON *bool) *cobra.Command {
	var porcelain bool
	cmd := &cobra.Command{
		Use:   "rollout",
		Short: "看节点端收敛的现状：目标版本、结论、不在目标上的每台机器（set、exclude、include 改设置）",
		Long: "面板记一个目标版本，每分钟看一遍所有机器，判定给谁发升级。mode 是总开关：off 不动，observe 只判定、不下发，on 按判定下发。\n" +
			"下发先给试点一台，升上去稳定满 10 分钟才放开下一批；有证据指向这个版本有问题（升完装回旧版、掉线没回来、节点起不来）就停发（state halted）。\n" +
			"查明是某台机器自己的事，用 exclude 把它排除就接着发。\n" +
			"缺省跟随：面板机上出现序号更高的节点包时自动把它定为目标；不想自动跟就 set --follow=false，之后要人 set --target current 指定。\n" +
			"输出先是四行摘要（制表符分列）：mode <模式> follow <是否跟随>；target <版本> <序号> <定下的时刻>；state <结论> <原因>；\n" +
			"total <就绪且没排除的台数> on_target <已在目标> open <任务在途> waiting <在等的> attention <要人处理的服务器数>。\n" +
			"再是不在目标上的每台机器一行：服务器名、处置（send、open、wait、skip、attention、faulty）、原因码、到点时刻、服务器 id、机器 id。\n" +
			"--porcelain 一行一个 KEY=VALUE：MODE、FOLLOW、TARGET_VERSION、TARGET_SERIAL、STATE、REASON、TOTAL、ON_TARGET、OPEN、\n" +
			"WAITING（处置是 wait 的台数）、ATTENTION（要人处理的服务器 id，逗号分隔）；没有的值留空。",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			body, err := newFleetClient(*socket).do(c.Context(), http.MethodGet, "/v1/servers/rollout", nil)
			if err != nil {
				return err
			}
			return printRollout(c.OutOrStdout(), body, *asJSON, porcelain)
		},
	}
	cmd.Flags().BoolVar(&porcelain, "porcelain", false, "一行一个 KEY=VALUE，给脚本读")

	var mode, target string
	var follow bool
	var pilots []string
	set := &cobra.Command{
		Use:   "set",
		Short: "改收敛的设置：总开关、是否跟随、目标、试点服务器（只改给出的几项）",
		Long: "改完打出新的现状，格式同 pandora fleet rollout。\n" +
			"--target current 把面板现在托管的节点包定为目标（重新指定同一个包会把这个目标的失败与退避记录清零重来），none 清空目标。\n" +
			"--pilot 整份替换试点名单，给空串清空。--mode off 是回滚开关：立刻不再发新的升级，已经发出去的任务照常走完。",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			req := map[string]any{}
			flags := c.Flags()
			if flags.Changed("mode") {
				req["mode"] = mode
			}
			if flags.Changed("follow") {
				req["follow"] = follow
			}
			if flags.Changed("target") {
				req["target"] = target
			}
			if flags.Changed("pilot") {
				// 空串是「清空」：不带进名单，面板收到的是空数组
				ids := []string{}
				for _, id := range pilots {
					if id = strings.TrimSpace(id); id != "" {
						ids = append(ids, id)
					}
				}
				req["pilots"] = ids
			}
			if len(req) == 0 {
				return &exitCodeError{code: 1, msg: "至少给一项要改的设置：--mode、--follow、--target、--pilot"}
			}
			body, err := newFleetClient(*socket).do(c.Context(), http.MethodPatch, "/v1/servers/rollout", req)
			if err != nil {
				return err
			}
			return printRollout(c.OutOrStdout(), body, *asJSON, false)
		},
	}
	set.Flags().StringVar(&mode, "mode", "", "总开关：off、observe 或 on")
	set.Flags().BoolVar(&follow, "follow", false, "面板带来序号更高的节点包时自动把它定为目标（库里缺省开；关掉写 --follow=false）")
	set.Flags().StringVar(&target, "target", "", "目标：current（面板现在托管的包）或 none（清空）")
	set.Flags().StringSliceVar(&pilots, "pilot", nil, "试点服务器 id，逗号分隔，按顺序优先")

	var why string
	exclude := &cobra.Command{
		Use:   "exclude <服务器 id>",
		Short: "把一台服务器加进暂不升名单（已在名单里就更新原因）",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			body, err := newFleetClient(*socket).do(c.Context(), http.MethodPut, "/v1/servers/rollout/excluded/"+args[0], map[string]string{"reason": why})
			if err != nil {
				return err
			}
			out := c.OutOrStdout()
			if *asJSON {
				_, err := fmt.Fprintln(out, strings.TrimSpace(string(body)))
				return err
			}
			return writeTSV(out, args[0], why)
		},
	}
	exclude.Flags().StringVar(&why, "why", "", "为什么暂不升（必填，1 到 200 字）")
	_ = exclude.MarkFlagRequired("why")

	include := &cobra.Command{
		Use:   "include <服务器 id>",
		Short: "把一台服务器移出暂不升名单（本来不在名单里也算做完）",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if _, err := newFleetClient(*socket).do(c.Context(), http.MethodDelete, "/v1/servers/rollout/excluded/"+args[0], nil); err != nil {
				return err
			}
			// 删除没有响应体，--json 时也只打服务器 id
			_, err := fmt.Fprintln(c.OutOrStdout(), args[0])
			return err
		},
	}

	cmd.AddCommand(set, exclude, include)
	return cmd
}
