package render

// Clash Meta 内置模板的 dns 段数据。
// 模板 A（redir-host）显式指定国内 DoH nameserver（阿里 223.5.5.5 + 腾讯 doh.pub），
// 防止安卓客户端缺省注入 8.8.4.4 / 1.0.0.1 明文 UDP 导致国内 App（如美团）解析错位或超时；
// 节点域名走 proxy-server-nameserver 与 proxy-server-nameserver-policy（见 clashMetaDoH）。
// 不引用 rule-set 与 geosite（见 clash_meta.go 的说明）。

const clashMetaDefaultNameserver = `[223.5.5.5, 119.29.29.29, 180.76.76.76, 182.254.118.118, 180.184.2.2]`
