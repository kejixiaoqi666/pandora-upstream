---
globs:
  - "panel/frontend/src/admin/screens/nodes/NodeForm.tsx"
  - "panel/frontend/src/admin/screens/nodes/NodeProtocol*"
  - "panel/frontend/src/admin/screens/nodes/NodeCreateWizard.tsx"
  - "panel/frontend/src/admin/screens/nodes/protocol-form*"
  - "panel/frontend/src/admin/screens/nodes/basic-form*"
  - "panel/frontend/src/admin/screens/nodes/logic.ts"
  - "panel/frontend/src/admin/screens/nodes/ParamRows.tsx"
  - "panel/frontend/src/admin/screens/nodes/form.module.css"
---

# 后台 · 节点协议表单

节点与服务器页的总则在 `screens-admin-nodes.md`。

节点协议表单（`NodeForm.tsx` + `logic.ts`）的后端口径，改表单或 PATCH 体前必读：

- `protocol_config` 写入是整体替换（普通键缺席即删除）；读接口按名字在任意深度抹掉敏感键（`password`、`private_key`、`psk`、`mask_password`…，见 `nodes/protocol-form.ts` 的 `REDACTED_KEYS`），PATCH 里缺席的敏感键后端按原路径补回。所以 PATCH 只在协议字段真的改了（或换了协议）才带 `protocol_config`。
- 编辑同一协议时敏感字段留空 = 不改、不带这个键（必填的也不算缺）；选填的敏感字段可点「清空」，保存前确认后显式发 `null`；换协议后端不补旧密钥，必填照常要填。
- 协议 schema 由后端 `GET v1/node-protocol-schemas` 给出（`status` 有 stable 与 experimental）。新建只列 stable（`protocol-form.isSelectable`）；编辑已有节点用 `protocol-form.editableProtocols`：stable 加这个节点自己的实验协议（下拉标「（实验）」，照常能改能存，只改倍率也不会被当成旧协议），别的实验协议不列，后台没有新建实验协议的入口。表单按 `fields`（表单元数据：中文名、`show_if` 条件显示、`required_unless` 条件必填（`protocol-form.fieldRequired`）、`advanced` 折叠、`default` 新建预填、`placeholder`、`option_labels`）的顺序渲染，没有 `fields` 时退回 `allowed_properties`；点号路径展开成嵌套对象；422 的 `protocol_config.<键>` 先按路径再按叶子名落回字段。不要在前端硬编码协议字段。
- 隐藏的字段（`show_if` 不满足）不写进 `protocol_config`、不校验必填；「有没有改动」按两次 `toProtocolConfig` 的结果比，只改隐藏字段不算改动。布尔字段表单值是 'true' / 'false'。
- 字段说明来自 schema 的 `hints`（回落、证书目录、REALITY 多值等），不在前端写死；`property_types` 的 `list`（REALITY 的 server_name / short_id）按逗号分隔录入，一个值存字符串、多个存数组。zod 里 `property_types` 是闭合枚举，后端加新类型要同步改 `schemas.ts`，否则整份 schema 解析失败。
- 新建时的默认值来自后端 `default`（`protocol-form.protocolDefaults`）；字段间联动只有一处：`protocol-form.withProtocolDefaults`（VLESS + REALITY + tcp 默认 `xtls-rprx-vision`，离开该组合清掉 Vision）；表单顶部提示在 `protocolNotices`（不加密的 CDN 传输要套 CDN 或 TLS；VMess 裸 tcp 特征明显；VLESS 不加密的裸 tcp 能保存但是明文、只适合可信线路，`VLESS_PLAINTEXT_TCP_NOTICE` 与后端 `vlessPlaintextTCPWarning` 同文）。保存后后端回的 `warnings` 照原文弹出。
