import { QueryView, Time } from '../../../ui'
import { CopyButton, KvList, KvRow, SectionTitle, Status, type StatusTone } from '../../kit'
import css from './detail.module.css'
import { useNodeIdentity } from './queries'
import type { NodeRow } from './schemas'

const IDENTITY_STATUS: Readonly<Record<string, [string, StatusTone]>> = {
  active: ['有效', 'ok'],
  rotating: ['轮换中', 'progress'],
  revoked: ['已吊销', 'danger'],
  expired: ['已过期', 'off'],
}

export function NodeIdentity({ node }: { node: NodeRow }) {
  const identity = useNodeIdentity(node.id)

  return (
    <div className={css.stack}>
      <SectionTitle>身份</SectionTitle>
      <QueryView query={identity} rows={3} isEmpty={() => false} empty={null}>
        {(d) => (
          <KvList boxed labelWidth={128}>
            <KvRow
              label="节点 ID"
              action={<CopyButton value={node.id} label="复制节点 ID" />}
            >
              <span className={css.mono}>{node.id}</span>
            </KvRow>
            <KvRow label="身份">
              {d.identity ? (
                <Status tone={IDENTITY_STATUS[d.identity.status]?.[1] ?? 'off'}>
                  {IDENTITY_STATUS[d.identity.status]?.[0] ?? d.identity.status} · #{d.identity.serial}
                </Status>
              ) : (
                '还没有身份（节点从未接入）'
              )}
            </KvRow>
            {d.identity && (
              <>
                <KvRow label="有效期">
                  <Time at={d.identity.issued_at} variant="absolute" /> 至 <Time at={d.identity.expires_at} variant="absolute" />
                </KvRow>
                {d.identity.revoked_at && <KvRow label="吊销时间"><Time at={d.identity.revoked_at} variant="absolute" /></KvRow>}
                <KvRow label="证书指纹" action={<CopyButton value={d.identity.fingerprint_sha256} label="复制证书指纹" />}>
                  <span className={`${css.mono} ${css.breakAll}`}>{d.identity.fingerprint_sha256}</span>
                </KvRow>
              </>
            )}
            {d.bootstrap_tokens_pending > 0 && <KvRow label="没用掉的安装令牌">{d.bootstrap_tokens_pending} 个</KvRow>}
          </KvList>
        )}
      </QueryView>
    </div>
  )
}
