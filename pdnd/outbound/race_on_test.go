//go:build race

package outbound

// raceEnabled：race 构建带 checkptr，上游 sing-vmess 服务端的 vision 用 uintptr 算字段地址会被它判死，
// 依赖这种服务端的回环测试在 race 下跳过（节点端自己的 vision 拷贝已改成反射取址，不受影响）。
const raceEnabled = true
