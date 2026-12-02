# HY3 最小可复核字节向量

状态：规范示例，使用虚构数据，不包含凭据。当前套件已有编解码测试，但尚未将下列向量装成独立跨实现 Golden 测试；此缺口不得算作已完成。

所有 hex 按左到右连续字节，整数为网络字节序；QUIC varint 使用最短合法编码。

## 1. TCP 请求（无 payload、无 padding）

目标 `example.test:80`（15 字节）：

```text
44 01                                      # varint(0x401)
0f                                         # 地址长度 15
65 78 61 6d 70 6c 65 2e 74 65 73 74 3a 38 30
00                                         # padding 长度 0
```

成功响应、无错误消息/填充：`00 00 00`。

## 2. UDP 消息（未套 FEC）

session_id=1，packet_id=2，不分片，目标 `example.test:53`（15 字节），payload ASCII `A`：

```text
00 00 00 01                                # session id
00 02                                      # packet id
00 01                                      # fragment id=0, count=1
0f                                         # 地址长度
65 78 61 6d 70 6c 65 2e 74 65 73 74 3a 35 33
41                                         # payload
```

这只是 UDP 编码向量，不表示服务端一定允许或能解析这个虚构域名。

## 3. FEC 组（k=2，group=0）

输入两个抽象 payload：`41`、`42 43`。这里测试 FEC 本身，不把单字节当成合法 HY2 UDP 消息。

| 帧 | hex |
|---|---|
| data index 0 | `00 00 00 00 41` |
| data index 1 | `00 00 01 00 42 43` |
| parity | `00 00 ff 02 00 03 03 43` |

推导：`00 01 41 00 XOR 00 02 42 43 = 00 03 03 43`。

若 data index 0 丢失，用 parity XOR `00 02 42 43` 得 `00 01 41 00`，长度字段 1，因此恢复 `41`。

禁止把本格式误写为 4 字节 GroupID/2 字节 Seq 或 Reed-Solomon K/M 帧。

## 4. TCP fallback

TLS 完成后发 ASCII `HY3TCP/1`：

```text
48 59 33 54 43 50 2f 31
```

随后一个内容为 `01 02 03` 的抽象包：`00 03 01 02 03`。仅测试包边界，不代表该内容是合法 QUIC。

## 5. 配置等价性（不是线协议 Golden）

[单节点导入契约](client-input.md) 的两份虚构配置应得到相同中立 HY3 settings；固定测试在 `pdnd/clientinput/input_test.go`。端口小数/越界、未知字段、重复键、SPKI/ClientHello 指纹误用、完整配置和不支持的扩展均应拒绝。`kernel` 的 `import-*` 集成用例把导入结果交给真实出站与 NativeCore，但不替代内核分支的真进程验收。

## 6. 尚待加入的向量

- obfs2：固定公开测试输入（派生参数、nonce、时间与填充）的 AEAD 输出，必须由独立实现或标准密码库交叉确认，不能临时随机值生成后直接宣称 Golden。
- FEC 组号/UDP 包号回绕，乱序、重复、两丢、短包、非法 count 与超界长度。
- MP 令牌拒绝/满组/跨用户行为和端口池 HMAC 选样固定输入输出。
- MASQUE HTTP/3 SETTINGS、请求流标识、Context ID、Capsule 子集与不支持路径的独立对端向量。
- Fless/Fraw 的方向票据、迁移、预共享及媒体仍待对应格式定稿，不能用基础帧向量代替。

## 7. Fless / Fraw 共用子流基础向量（开发中）

目标确认成功、数据 ASCII `ABC`、方向FIN，连续字节为：

```text
01 00                 # version=1，status=成功
01 00 03 41 42 43     # kind=数据，长度3，ABC
00 00 00              # kind=方向FIN，长度0
```

目标拒绝为 `01 01`，不得后随内部错误文本。`pdnd/internal/streamframe/stream_test.go` 用独立固定hex核对发送，并逐字节喂入验证读取；不是只让同一编解码器自回环。该向量仅覆盖基础子流，不表示Fless/Fraw完整wire或第三方互通已完成。

## 8. Fraw 预共享认证描述固定向量（开发中）

独立生成器：[preshared-vector.cjs](../../pdnd/frawwire/testdata/preshared-vector.cjs)，只用Node标准crypto，不调用Go或Pion编码器。核对测试为 `TestPresharedParametersIndependentGolden`。全部输入均为公开虚构夹具。

- 口令：`public-preshared-password`；key为其UTF-8字节的SHA256。
- MAC输入：ASCII `pandora/fraw/preshared/v1`、一个NUL字节、下列UTF-8 JSON；无BOM、空白或换行，字段顺序固定，proof为空。
- 当前Pion的ICEProtocolUDP序列化为数字1、DTLSRoleClient为数字2；候选type通过MarshalText序列化为host字符串。不得使用String()输出替代实际JSON。

```json
{"version":1,"scope":"01010101010101010101010101010101","user":"public-user-fixture","session":"02020202020202020202020202020202","role":"controlling","issued_at":1800000000,"expires_at":1800000060,"ice":{"usernameFragment":"publicIceUser","password":"publicIceFixturepublicIceFixture","iceLite":false},"candidates":[{"foundation":"1234","priority":2130706431,"address":"192.0.2.1","protocol":1,"port":23456,"type":"host","component":1,"relatedAddress":"","relatedPort":0,"tcpType":"","sdpMid":"","sdpMLineIndex":0}],"dtls":{"role":2,"fingerprints":[{"algorithm":"sha-256","value":"01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01"}]},"sctp":{"maxMessageSize":16384},"proof":""}
```

HMAC-SHA256结果（hex）：`00b35ef9c5e6468f9c2f792ec90b89245004c378aaf147bbb0e10a5d04295c88`。线上proof为该32字节的无填充base64url编码，不是hex。测试在Unix时间1800000001验证该签名描述。

该单例只证明这一公开输入的跨语言认证字节一致；缺失默认值、字符串转义等完整规范化矩阵和独立Fraw对端仍待验，不代表预共享分发、媒体或整个wire已经冻结。
