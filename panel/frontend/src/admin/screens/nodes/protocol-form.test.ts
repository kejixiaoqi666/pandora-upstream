import { describe, expect, it } from 'vitest'
import { protocolLabel } from './logic'
import { protocolChanged } from './basic-form'
import {
  editableProtocols,
  isSelectable,
  mapProtocolErrors,
  protocolFields,
  protocolNotices,
  VLESS_PLAINTEXT_TCP_NOTICE,
  protocolSummary,
  enumOptions,
  fieldVisible,
  visibleFields,
  protocolDefaults,
  type ProtocolField,
  realityEnabled,
  configUsesReality,
  realityKeypairToast,
  withRealityKeypair,
  VISION_FLOW,
  withProtocolDefaults,
  clearableSecret,
  toFormValues,
  toProtocolConfig,
} from './protocol-form'
import { nodeRowSchema } from './schemas'
import { SCHEMAS, miniSchema, row, schemaOf } from './testing'

describe('schemas', () => {
  it('accepts the real schema dump: 13 stable protocols, hy3 / fless / fraw experimental', () => {
    expect(SCHEMAS).toHaveLength(16)
    expect(SCHEMAS.filter((s) => s.status === 'stable')).toHaveLength(13)
    expect(SCHEMAS.filter(isSelectable)).toHaveLength(13)
    // 实验协议新建时不列；编辑已有的那一个节点时只把它自己的协议留在下拉里
    expect(SCHEMAS.filter((s) => s.status === 'experimental').map((s) => s.node_type).sort()).toEqual(['fless', 'fraw', 'hy3'])
    expect(SCHEMAS.filter(isSelectable).some((s) => ['fless', 'fraw', 'hy3'].includes(s.node_type))).toBe(false)
    expect(editableProtocols(SCHEMAS, 'vless')).toHaveLength(13)
    const forHy3 = editableProtocols(SCHEMAS, 'hy3').map((s) => s.node_type)
    expect(forHy3).toHaveLength(14)
    expect(forHy3).toContain('hy3')
    expect(forHy3).not.toContain('fless')
    expect(protocolLabel('hy3')).toBe('HY3')
    expect(SCHEMAS.some((s) => s.status === 'legacy-read-compatible' || s.node_type === 'v2ray' || s.node_type === 'hysteria')).toBe(false)
    // Go 的 nil required 归一成 []（mieru 没有必填项）
    expect(schemaOf('mieru').required).toEqual([])
    expect(row().granted_plans).toEqual([])
    // 标签与时段倍率：Go 的 nil 切片按 null 来也归一成 []
    expect(row().tags).toEqual([])
    expect(row().traffic_rate_schedule).toEqual([])
  })

  it('keeps the edit-form fields out of the list row shape', () => {
    const listed = nodeRowSchema.parse(row())
    for (const k of ['protocol_config', 'traffic_rate', 'protocol_schema_version', 'config_validated_at']) expect(listed).not.toHaveProperty(k)
    expect(row().protocol_config).toMatchObject({ network: 'tcp' })
  })
})

describe('protocol form', () => {
  const meta = miniSchema({
    node_type: 'meta',
    required: ['flow'],
    allowed_properties: ['network', 'flow', 'mtu'],
    enums: { network: ['tcp', 'ws'], flow: ['a', 'b'] },
    fields: [
      { path: 'network', label: '传输方式', default: 'tcp' },
      { path: 'flow', label: '流控', show_if: { network: ['tcp', ''] } },
      { path: 'mtu', label: 'MTU', advanced: true, show_if: { network: ['mkcp'] } },
    ],
  })

  it('orders protocolFields from fields metadata and uses labels', () => {
    const fields = protocolFields(meta)
    expect(fields.map((f) => f.path)).toEqual(['network', 'flow', 'mtu'])
    expect(fields.find((f) => f.path === 'flow')!.label).toBe('流控')
  })

  it('falls back to path labels and required-first without fields metadata', () => {
    // 去掉 fields 元数据，测退回路径（mock 的协议定义现在带 fields）
    const ss = protocolFields({ ...schemaOf('shadowsocks'), fields: undefined })
    expect(ss[0]!.path).toBe('cipher')
    expect(ss[0]!.label).toBe('cipher')
  })

  it('fieldVisible requires every show_if key to match form strings', () => {
    const fields = protocolFields(meta)
    const flow = fields.find((f) => f.path === 'flow')!
    expect(fieldVisible(flow, { network: 'tcp' })).toBe(true)
    expect(fieldVisible(flow, { network: '' })).toBe(true)
    expect(fieldVisible(flow, { network: 'ws' })).toBe(false)
  })

  it('protocolDefaults stringifies numbers and booleans', () => {
    const s = miniSchema({
      node_type: 'defs',
      allowed_properties: ['flag', 'port'],
      property_types: { port: 'number' },
      fields: [{ path: 'flag', label: '开关', default: false }, { path: 'port', label: '端口', default: 443 }],
    })
    expect(protocolDefaults(protocolFields(s))).toEqual({ flag: 'false', port: '443' })
  })

  it('enumOptions adds optional empty choice with option_labels', () => {
    const f = protocolFields(
      miniSchema({
        node_type: 'en',
        allowed_properties: ['tls'],
        enums: { tls: ['0', '2'] },
        fields: [{ path: 'tls', label: '加密', option_labels: { '': '留空', '2': 'REALITY' } }],
      }),
    )[0]!
    expect(enumOptions({ ...f, required: false })[0]).toEqual({ value: '', label: '留空' })
    expect(enumOptions({ ...f, required: true }).some((o) => o.value === '')).toBe(false)
  })

  it('toProtocolConfig skips hidden fields and writes boolean false', () => {
    const fields = protocolFields(meta)
    const { config, errors } = toProtocolConfig(fields, { network: 'ws', flow: 'a' })
    expect(config).toEqual({ network: 'ws' })
    expect(errors).toEqual({})
    const bool = protocolFields(
      miniSchema({ node_type: 'b', allowed_properties: ['x'], property_types: { x: 'boolean' }, fields: [{ path: 'x', label: 'X' }] }),
    )
    expect(toProtocolConfig(bool, { x: 'false' }).config).toEqual({ x: false })
  })

  it('protocolChanged ignores edits to hidden fields', () => {
    const fields = protocolFields(meta)
    const initial = { network: 'ws', flow: '' }
    expect(protocolChanged(fields, initial, { network: 'ws', flow: 'a' })).toBe(false)
  })

  it('derives sensitive leaves and list/json kinds from real schema', () => {
    const vless = protocolFields(schemaOf('vless'))
    expect(vless.find((f) => f.path === 'reality_settings.private_key')!.sensitive).toBe(true)
    expect(vless.find((f) => f.path === 'headers')!.kind).toBe('json')
  })

  it('flattens stored config and rebuilds nested typed config', () => {
    const s = schemaOf('vless')
    const fields = protocolFields(s)
    const values = toFormValues(fields, { network: 'tcp', tls: 2, reality_settings: { dest: 'a:443', private_key: 'SECRET' } })
    expect(values.tls).toBe('2')
    expect(values['reality_settings.private_key']).toBe('')
    const { config, errors } = toProtocolConfig(fields, { ...values, 'reality_settings.private_key': 'K', mtu: 'x' }, s.property_types)
    expect(config).toMatchObject({ network: 'tcp', tls: 2, reality_settings: { dest: 'a:443', private_key: 'K' } })
    // mtu 只在 network=mkcp 时显示：隐藏时不校验、不写入
    expect(errors).toEqual({})
    expect(config).not.toHaveProperty('mtu')
    const mkcp = toProtocolConfig(fields, { ...values, network: 'mkcp', 'reality_settings.private_key': 'K', mtu: 'x' }, s.property_types)
    expect(mkcp.errors.mtu).toBe('填数字')
  })

  it('R106: blank secrets when editing same protocol; explicit null when cleared', () => {
    const s = schemaOf('vless')
    const fields = protocolFields(s)
    const values = toFormValues(fields, { network: 'tcp', tls: 2, reality_settings: { dest: 'a:443' } })
    const kept = toProtocolConfig(fields, values, s.property_types, { keepSecrets: true })
    expect(JSON.stringify(kept.config)).not.toContain('private_key')
    const optional = fields.find((f) => clearableSecret(f))!
    const cleared = new Set([optional.path])
    expect(protocolChanged(fields, values, values, cleared)).toBe(true)
  })

  it('REALITY applies to vless/trojan with tls=2', () => {
    const fields = protocolFields(schemaOf('vless'))
    const initial = toFormValues(fields, { network: 'tcp', tls: 2 })
    expect(realityEnabled('vless', initial)).toBe(true)
    expect(realityEnabled('trojan', { tls: '2' })).toBe(true)
    expect(realityEnabled('vmess', { tls: '2' })).toBe(false)
    // 已保存的配置里 tls 是数字；旧写法是扁平的 security=reality
    expect(configUsesReality('vless', { tls: 2, reality_settings: {} })).toBe(true)
    expect(configUsesReality('vless', { tls: 1 })).toBe(false)
    expect(configUsesReality('vless', { security: 'reality' })).toBe(true)
    expect(configUsesReality('anytls', { security: 'reality' })).toBe(true)
    expect(configUsesReality('shadowsocks', {})).toBe(false)
  })

  it('AnyTLS uses security=reality: REALITY fields replace the certificate fields', () => {
    const fields = protocolFields(schemaOf('anytls'))
    expect(realityEnabled('anytls', { security: 'reality' })).toBe(true)
    expect(realityEnabled('anytls', { security: '' })).toBe(false)
    expect(realityEnabled('anytls', { tls: '2' })).toBe(false)
    const shown = (values: Record<string, string>) => visibleFields(fields, values).map((f) => f.path)
    const reality = shown({ security: 'reality' })
    expect(reality).toEqual(expect.arrayContaining(['reality_settings.dest', 'reality_settings.private_key', 'reality_settings.short_id']))
    expect(reality).not.toContain('cert_mode')
    expect(reality).not.toContain('tls')
    const plain = shown({})
    expect(plain).toEqual(expect.arrayContaining(['cert_mode', 'tls']))
    expect(plain).not.toContain('reality_settings.dest')
    // 隐藏的证书字段不进提交体，REALITY 参数进
    const config = toProtocolConfig(fields, { security: 'reality', 'reality_settings.dest': 'www.apple.com:443', cert_mode: 'acme' }).config
    expect(config).toMatchObject({ security: 'reality', reality_settings: { dest: 'www.apple.com:443' } })
    expect(config).not.toHaveProperty('cert_mode')
  })

  it('withProtocolDefaults and protocolNotices stay aligned with backend rules', () => {
    expect(withProtocolDefaults('vless', 'tls', { tls: '2' }).flow).toBe(VISION_FLOW)
    expect(protocolNotices('vless', { tls: '0', network: 'ws' })[0]).toContain('需要套 CDN 或 TLS')
    // VLESS 明文裸 tcp 能保存，只提示（与后端 vlessPlaintextTCPWarning 同文）；REALITY、TLS 不提示
    expect(protocolNotices('vless', { tls: '0', network: 'tcp' })).toEqual([VLESS_PLAINTEXT_TCP_NOTICE])
    expect(protocolNotices('vless', { tls: '0' })).toEqual([VLESS_PLAINTEXT_TCP_NOTICE])
    expect(VLESS_PLAINTEXT_TCP_NOTICE).toContain('可信线路')
    expect(VLESS_PLAINTEXT_TCP_NOTICE).not.toContain('拒绝')
    expect(protocolNotices('vless', { tls: '2', network: 'tcp' })).toEqual([])
    expect(protocolNotices('vless', { tls: '1', network: 'tcp' })).toEqual([])
  })

  it('VLESS / VMess plain TLS: certificate fields follow tls=1, Vision is allowed but not auto-filled', () => {
    for (const nodeType of ['vless', 'vmess']) {
      const fields = protocolFields(schemaOf(nodeType))
      const tls = fields.find((f) => f.path === 'tls')!
      expect(tls.options).toContain('1')
      const mode = fields.find((f) => f.path === 'cert_mode')!
      expect(mode.options).toEqual(['self', 'acme', 'file'])
      expect(fieldVisible(mode, { tls: '1' })).toBe(true)
      expect(fieldVisible(mode, { tls: '0' })).toBe(false)
      expect(fieldVisible(mode, { tls: '2' })).toBe(false)
      const dns = fields.find((f) => f.path === 'dns_env')!
      expect(fieldVisible(dns, { tls: '1', cert_mode: 'acme', cert_challenge: 'dns' })).toBe(true)
      expect(fieldVisible(dns, { tls: '0', cert_mode: 'acme', cert_challenge: 'dns' })).toBe(false)
    }
    expect(schemaOf('vmess').enums?.tls).toEqual(['0', '1'])
    // tls=1 + tcp：Vision 允许，但不自动填；换到 ws 才清掉
    expect(withProtocolDefaults('vless', 'tls', { tls: '1', network: 'tcp', flow: '' }).flow).toBe('')
    expect(withProtocolDefaults('vless', 'tls', { tls: '1', network: 'tcp', flow: VISION_FLOW }).flow).toBe(VISION_FLOW)
    expect(withProtocolDefaults('vless', 'network', { tls: '1', network: 'ws', flow: VISION_FLOW }).flow).toBe('')
    expect(withProtocolDefaults('vless', 'tls', { tls: '2', network: 'tcp', flow: '' }).flow).toBe(VISION_FLOW)
    expect(protocolNotices('vless', { tls: '1', network: 'xhttp' })[0]).toContain('不支持 xhttp')
    expect(protocolNotices('vless', { tls: '1', network: 'ws' })).toEqual([])
    // h2 只有加密承载才有客户端能连；开了 TLS 或 REALITY 不再提示
    expect(protocolNotices('vless', { tls: '0', network: 'h2' })[0]).toContain('h2 传输必须启用 TLS')
    expect(protocolNotices('vmess', { tls: '', network: 'h2' })[0]).toContain('h2 传输必须启用 TLS')
    expect(protocolNotices('vless', { tls: '1', network: 'h2' })).toEqual([])
    expect(protocolNotices('vless', { tls: '2', network: 'h2' })).toEqual([])
    const flow = protocolFields(schemaOf('vless')).find((f) => f.path === 'flow')!
    expect(fieldVisible(flow, { tls: '1', network: 'tcp' })).toBe(true)
    expect(fieldVisible(flow, { tls: '0', network: 'tcp' })).toBe(false)
  })

  it('toFormValues defaults missing cert_mode to file for legacy configs', () => {
    const fields: ProtocolField[] = [
      {
        path: 'cert_mode',
        kind: 'enum',
        options: ['acme', 'file'],
        required: true,
        sensitive: false,
        label: '证书模式',
        advanced: false,
        showIf: null,
        defaultValue: 'acme',
        optionLabels: {},
      },
    ]
    expect(toFormValues(fields, { cert_path: '/etc/pandora-native/certs/a/fullchain.pem' }).cert_mode).toBe('file')
    expect(toFormValues(fields, { cert_mode: 'acme' }).cert_mode).toBe('acme')
  })

  it('DNS-01 fields only show for acme + dns and the credential never round-trips', () => {
    const fields = protocolFields(schemaOf('hysteria2'))
    const byPath = (p: string) => fields.find((f) => f.path === p)!
    const challenge = byPath('cert_challenge')
    const provider = byPath('dns_provider')
    const env = byPath('dns_env')
    expect(challenge.kind).toBe('enum')
    expect(challenge.defaultValue).toBe('http')
    expect(provider.options).toContain('cloudflare')
    expect(provider.options).toContain('alidns')
    expect(env.kind).toBe('json')
    expect(env.sensitive).toBe(true)

    const visible = (values: Record<string, string>) => fields.filter((f) => ['cert_challenge', 'dns_provider', 'dns_env'].includes(f.path) && fieldVisible(f, values)).map((f) => f.path)
    expect(visible({ cert_mode: 'file' })).toEqual([])
    expect(visible({ cert_mode: 'acme', cert_challenge: 'http' })).toEqual(['cert_challenge'])
    expect(visible({ cert_mode: 'acme', cert_challenge: 'dns' })).toEqual(['cert_challenge', 'dns_provider', 'dns_env'])

    // 读接口抹掉了 dns_env：表单留空，保存时缺席（后端按原值补回），不会把空串当成清空
    const stored = { cert_mode: 'acme', cert_challenge: 'dns', dns_provider: 'cloudflare' }
    const values = toFormValues(fields, stored)
    expect(values.dns_env).toBe('')
    const { config, errors } = toProtocolConfig(fields, values, schemaOf('hysteria2').property_types, { keepSecrets: true })
    expect(errors).toEqual({})
    expect(config).toMatchObject({ cert_mode: 'acme', cert_challenge: 'dns', dns_provider: 'cloudflare' })
    expect(config).not.toHaveProperty('dns_env')

    // 填了凭据：按 JSON 对象写入；不是合法 JSON 要标红
    const filled = toProtocolConfig(fields, { ...values, dns_env: '{"CLOUDFLARE_DNS_API_TOKEN":"t"}' }, schemaOf('hysteria2').property_types, { keepSecrets: true })
    expect(filled.config.dns_env).toEqual({ CLOUDFLARE_DNS_API_TOKEN: 't' })
    const broken = toProtocolConfig(fields, { ...values, dns_env: '{oops' }, schemaOf('hysteria2').property_types, { keepSecrets: true })
    expect(broken.errors.dns_env).toBe('不是合法的 JSON')

    // 改回 HTTP-01：三个 DNS 键藏起来，不进请求
    const back = toProtocolConfig(fields, { ...values, cert_challenge: 'http', dns_env: '{"X":"y"}' }, schemaOf('hysteria2').property_types, { keepSecrets: true })
    expect(back.config).not.toHaveProperty('dns_provider')
    expect(back.config).not.toHaveProperty('dns_env')
  })

  it('maps protocol_config.* 422 keys onto form fields', () => {
    const fields = protocolFields(schemaOf('vless'))
    const out = mapProtocolErrors(fields, { 'protocol_config.tls': 'x', 'protocol_config.private_key': 'y', name: 'z' })
    expect(out.byField).toEqual({ tls: 'x', 'reality_settings.private_key': 'y' })
    expect(out.rest).toEqual({ name: 'z' })
  })
})

describe('protocolSummary', () => {
  const ssSummarySchema = miniSchema({
    node_type: 'shadowsocks',
    allowed_properties: ['cipher', 'password', 'note_adv', 'flow', 'flag'],
    enums: { cipher: ['aes-256-gcm'], flow: ['plain'] },
    property_types: { flag: 'boolean' },
    fields: [
      { path: 'cipher', label: '加密', option_labels: { 'aes-256-gcm': 'AES-256-GCM' } },
      { path: 'password', label: '密码' },
      { path: 'note_adv', label: '备注', advanced: true },
      { path: 'flow', label: '流控', show_if: { cipher: ['aes-256-gcm'] } },
      { path: 'flag', label: 'UDP', default: true },
    ],
  })

  it('builds rows from schema with visibility, secrets and types', () => {
    const node = row({
      node_type: 'shadowsocks',
      server_port: 8388,
      protocol_config: { cipher: 'aes-256-gcm', password: 'x', flow: 'plain', flag: true },
    })
    const rows = protocolSummary(ssSummarySchema, node)
    expect(rows[0]).toEqual({ label: '协议', value: 'Shadowsocks' })
    expect(rows[1]).toEqual({ label: '监听端口', value: '8388' })
    expect(rows.find((r) => r.label === '密码')).toEqual({ label: '密码', value: '不回显', muted: true })
    expect(rows.find((r) => r.label === '加密')).toEqual({ label: '加密', value: 'AES-256-GCM' })
    expect(rows.find((r) => r.label === 'UDP')).toEqual({ label: 'UDP', value: '开启' })
    expect(rows.some((r) => r.label === '备注')).toBe(false)
    expect(rows.some((r) => r.label === '流控')).toBe(true)
  })

  it('carries the backend hint of each row, secret and unset ones included', () => {
    const schema = miniSchema({
      node_type: 'shadowsocks',
      allowed_properties: ['cipher', 'password', 'flag'],
      enums: { cipher: ['aes-256-gcm'] },
      property_types: { flag: 'boolean' },
      hints: { cipher: '加密方式说明', password: '密码说明', flag: '开关说明' },
      fields: [
        { path: 'cipher', label: '加密' },
        { path: 'password', label: '密码' },
        { path: 'flag', label: 'UDP' },
      ],
    })
    const rows = protocolSummary(schema, row({ node_type: 'shadowsocks', server_port: 1, protocol_config: { cipher: 'aes-256-gcm', password: 'x' } }))
    expect(rows.find((r) => r.label === '加密')?.hint).toBe('加密方式说明')
    expect(rows.find((r) => r.label === '密码')).toMatchObject({ value: '不回显', hint: '密码说明' })
    expect(rows.find((r) => r.label === 'UDP')).toMatchObject({ value: '未设置', hint: '开关说明' })
    expect(rows[0]).not.toHaveProperty('hint')
  })

  it('hides fields when show_if fails and only two rows without schema', () => {
    const hidden = row({
      node_type: 'shadowsocks',
      server_port: null,
      protocol_config: { cipher: 'other' },
    })
    const rows = protocolSummary(ssSummarySchema, hidden)
    expect(rows.some((r) => r.label === '流控')).toBe(false)
    expect(rows[1]).toEqual({ label: '监听端口', value: '未设置', muted: true })
    expect(protocolSummary(undefined, row({ node_type: 'vless', server_port: 443 }))).toHaveLength(2)
  })
})

describe('withRealityKeypair', () => {
  const k = { private_key: 'GEN-PRIV', public_key: 'GEN-PUB', short_id: 'ab12' }

  it('keeps a short_id the admin already typed and still replaces both keys', () => {
    const { values, keptShortId } = withRealityKeypair({ tls: '2', 'reality_settings.short_id': '0123abcd', 'reality_settings.private_key': 'OLD' }, k)
    expect(keptShortId).toBe(true)
    expect(values).toMatchObject({ tls: '2', 'reality_settings.private_key': 'GEN-PRIV', 'reality_settings.public_key': 'GEN-PUB', 'reality_settings.short_id': '0123abcd' })
    expect(realityKeypairToast(keptShortId)).toContain('short_id 保留你填的值')
  })

  it('fills short_id only when it is empty or blank', () => {
    expect(withRealityKeypair({ tls: '2' }, k).values['reality_settings.short_id']).toBe('ab12')
    const blank = withRealityKeypair({ 'reality_settings.short_id': '  ' }, k)
    expect(blank.keptShortId).toBe(false)
    expect(blank.values['reality_settings.short_id']).toBe('ab12')
    expect(realityKeypairToast(false)).toBe('已生成 REALITY 密钥对，私钥保存后不再回显')
  })
})
