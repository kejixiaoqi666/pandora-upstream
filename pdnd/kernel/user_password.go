package kernel

import "github.com/aegispanel/nodeagent/core"

// proxyUser 是 SOCKS / HTTP 代理与 Naive 共用的「用户 + 口令」记录。
type proxyUser struct {
	user     core.User
	password string
}
