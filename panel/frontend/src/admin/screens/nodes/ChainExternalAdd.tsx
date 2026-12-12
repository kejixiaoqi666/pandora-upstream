import { useMutation } from '@tanstack/react-query'
import { useMemo, useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, Checkbox, Modal, TextArea, useToast } from '../../../ui'
import { chainMemberSchema, type ChainGroup } from './chain'
import { externalSummary, parseExternalText } from './chain-external'
import css from './nodes.module.css'
import { useFailure, useIntentKey, useInvalidateNodes } from './queries'

/**
 * 给链式组导入外部落地：粘贴分享链接（ss / socks5 / http(s) / vless / vmess / trojan / anytls / hysteria2 / tuic，可多行或整段 BASE64 订阅）或 Clash 配置，
 * 逐条预览、勾选后逐条加成员。入口节点按填的出站直接拨出，不经我们的落地节点、不建内部链路。
 */
export function ChainExternalAdd({ group: g, onClose }: { group: ChainGroup; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const intent = useIntentKey()
  const [text, setText] = useState('')
  const [off, setOff] = useState<Set<number>>(new Set())
  // 本次弹窗里已加成功的条目（按序号）：中途失败后再点只发剩下的
  const [done, setDone] = useState<Set<number>>(new Set())

  const parsed = useMemo(() => (text.trim() ? parseExternalText(text) : []), [text])
  const picked = parsed.flatMap((p, i) => (p.item && !off.has(i) && !done.has(i) ? [{ i, item: p.item }] : []))

  const save = useMutation({
    mutationFn: async () => {
      for (const { i, item } of picked) {
        const body = { name: item.name, external: { type: item.type, settings: item.settings } }
        await api.post(`v1/chain-groups/${g.id}/members`, chainMemberSchema, { body, idempotencyKey: intent.keyFor([g.id, body]) })
        intent.reset()
        setDone((prev) => new Set(prev).add(i))
      }
      return picked.length
    },
    onSuccess: (n) => {
      toast(`已加入 ${n} 个外部落地`)
      void invalidate()
      onClose()
    },
    onError: (e) => {
      fail(e, { intent })
      void invalidate()
    },
  })

  const edit = (v: string) => {
    setText(v)
    setOff(new Set())
    setDone(new Set())
  }
  const flip = (i: number) =>
    setOff((prev) => {
      const next = new Set(prev)
      if (next.has(i)) next.delete(i)
      else next.add(i)
      return next
    })

  return (
    <Modal
      open
      onClose={onClose}
      size={640}
      title={`导入外部落地到「${g.name}」`}
      actions={
        <>
          <Button size="dialog" variant="text" onClick={onClose}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={save.isPending} disabled={picked.length === 0} onClick={() => save.mutate()}>
            {picked.length > 0 ? `加入 ${picked.length} 个` : '加入'}
          </Button>
        </>
      }
    >
      <div className={css.stack}>
        <TextArea
          label="分享链接或 Clash 配置"
          hint="一行一条，或整段订阅"
          rows={6}
          mono
          value={text}
          disabled={save.isPending}
          onChange={(e) => edit(e.target.value)}
          placeholder={'ss://...#香港\nsocks5://user:pass@a.example:1080#日本'}
          data-autofocus=""
        />
        {parsed.length > 0 && (
          <div className={css.stack} role="list" aria-label="解析结果">
            {parsed.map((p, i) =>
              p.item ? (
                <div key={i} role="listitem">
                  <Checkbox label={`${p.item.name} · ${externalSummary(p.item)}${done.has(i) ? '（已加入）' : ''}`} checked={!off.has(i)} disabled={save.isPending || done.has(i)} onChange={() => flip(i)} />
                </div>
              ) : (
                <div key={i} role="listitem" className={css.faint}>
                  跳过 {p.source}：{p.error}
                </div>
              ),
            )}
          </div>
        )}
        <div className={css.faint}>支持 ss、socks5、http(s)、vless、vmess、trojan、anytls、hysteria2、tuic 链接（可整段 BASE64 订阅）与 Clash 配置里的 proxies；只收裸 TCP 承载（ws、grpc 等传输暂不支持），vless 等新协议要入口节点端已升级。</div>
        <div className={css.faint}>外部落地不经我们的落地节点：订阅里一个一条线路，用量照旧在入口按倍率扣；之后可在编辑里改名称和倍率。</div>
      </div>
    </Modal>
  )
}
