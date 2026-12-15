# A1：从页面注册到拉取订阅

在仓库根运行 `bash panel/frontend/tests/browser/run-a1.sh`。orb 已装好依赖但当前会话没有 Docker 组权限时用：

```bash
sg docker -c 'bash panel/frontend/tests/browser/run-a1.sh'
```

需要 Docker、Go、能直接执行 TypeScript 的 Node（建议 24 或更新），以及 `panel/frontend` 下的 `npm ci` 和 `npx playwright install --only-shell chromium`。预留本机端口 19000、19001、19443 和冒烟种子回调端口 18089，不要并行跑两套。脚本重新构建前端，从工作树复制 Go 源码到临时目录嵌入产物，使用独立 PostgreSQL、Redis、serve、worker 和 nodesim。退出时拆栈并清理临时目录，不使用开发库，不保留链接、测试密钥或跟踪文件。

先跑正常 A 组（含另买一份和续费），再各用一个新用户跑四次负对照。只有正常路径成功且四次都命中指定 A1 断言才返回 0。现有 CI 只跑正常路径。

| 对照 | 注入位置 | 应命中 |
| --- | --- | --- |
| address | 浏览器写剪贴板时改路径前缀，令牌和尾号不变 | 原样请求返回 404 |
| missing | 本次核账的临时视图隐藏订阅 | 权益 0 份 |
| duplicate | 临时视图重复返回同单交易 | 入账 2 笔 |
| foreign | 将实际拉取并解析出的节点密码换成另一用户的凭据 | 凭据不匹配 |

临时视图只影响一次查询，不写坏账本。对照证明检查能识别这些错误输入，不制造真实结算故障。付款用演示渠道签名回调；订阅按 sing-box 的 User-Agent 请求并解析，节点模拟器不运行代理内核，不证明第三方支付或客户端真连。
