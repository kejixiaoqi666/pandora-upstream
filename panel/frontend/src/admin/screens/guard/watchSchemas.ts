import { z } from 'zod'

// 观察组（v1/guard/watch-groups 等）：怀疑有内鬼时把一批订阅隔离进观察组，组内订阅的真地址换成本组诱饵；各组诱饵不同，哪个被封就查哪组。
const int = z.number().int()
const count = int.nonnegative()

export const watchBaitSchema = z.object({ real_host: z.string(), bait_host: z.string(), bait_port: count })
export type WatchBait = z.output<typeof watchBaitSchema>

export const watchGroupSchema = z.object({
  id: int,
  name: z.string(),
  note: z.string(),
  closed: z.boolean(),
  created_at: z.string(),
  members: count,
  baits: z.array(watchBaitSchema),
})
export type WatchGroup = z.output<typeof watchGroupSchema>

export const watchGroupsResponse = z.object({ enabled: z.boolean(), groups: z.array(watchGroupSchema) })

const watchCandidateSchema = z.object({
  subscription_id: z.string(),
  user_id: z.string(),
  uid: int,
  email: z.string(),
  reseller: z.boolean(),
  insider: z.boolean(),
  pulls: count,
  ips: count,
  first_at: z.string(),
  last_at: z.string(),
  group_id: int,
  group_name: z.string(),
})
export type WatchCandidate = z.output<typeof watchCandidateSchema>
export const watchPreviewResponse = z.object({ rows: z.array(watchCandidateSchema), truncated: z.boolean() })

const watchMemberSchema = z.object({
  subscription_id: z.string(),
  user_id: z.string(),
  uid: int,
  email: z.string(),
  reseller: z.boolean(),
  insider: z.boolean(),
  reason: z.string(),
  joined_at: z.string(),
})
export type WatchMember = z.output<typeof watchMemberSchema>
export const watchMembersResponse = z.object({ members: z.array(watchMemberSchema) })

export const watchJoinResponse = z.object({ joined: count, moved: count, unchanged: count, skipped_insider: count, not_found: z.array(int) })
export const watchSplitResponse = z.object({ groups: z.array(watchGroupSchema), skipped_insider: count })
export const watchReleaseResponse = z.object({ released: count })
export const watchPromoteResponse = z.object({ accounts: count, released: count })
