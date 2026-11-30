package render

// Clash Meta 内置模板的 dns 段数据。普通域名不写 nameserver 与 nameserver-policy（走系统 DNS），
// 只有节点域名走 proxy-server-nameserver 与 proxy-server-nameserver-policy（我们自己的 DoH，见 clashMetaDoH）。
// 不引用 rule-set 与 geosite（见 clash_meta.go 的说明）。

const clashMetaDefaultNameserver = `[223.5.5.5, 119.29.29.29, 180.76.76.76, 182.254.118.118, 180.184.2.2]`
