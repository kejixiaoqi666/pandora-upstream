package render

// Clash Meta 内置模板的 dns 段数据。模板 A（redir-host）的 nameserver 显式写国内 DoH（clashMetaDoH，阿里与腾讯）：
// 不写时部分安卓客户端自己补上明文的境外 DNS，国内 App（如美团）解析错位或超时。不写 nameserver-policy（只有模板 B 用）。
// 节点域名走 proxy-server-nameserver 与 proxy-server-nameserver-policy（我们自己的 DoH）。
// 不引用 rule-set 与 geosite（见 clash_meta.go 的说明）。

const clashMetaDefaultNameserver = `[223.5.5.5, 119.29.29.29, 180.76.76.76, 182.254.118.118, 180.184.2.2]`
