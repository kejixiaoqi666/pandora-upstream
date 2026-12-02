import { useState } from 'react'
import { isApiError } from '../../../core/api'
import { failureText } from '../../../core/error-ref'
import { Empty, Input, TextArea, useToast } from '../../../ui'
import { Btn, Hero, Meta, Note, Sticker } from '../../kit'
import { formatDate } from '../common/traffic'
import { useApply, useInvalidateReseller, type ResellerMe } from './api'
import css from './Reseller.module.css'

// 申请页：没开放时说暂未开放；审核中只显示进度；被驳回显示原因并可以重填。
export function Apply({ me }: { me: ResellerMe }) {
  const app = me.application
  if (app?.status === 'pending') {
    return (
      <Hero as="section" aria-label="申请进度" pill="审核中">
        <Sticker as="h2">分销申请已提交</Sticker>
        <Meta>
          {formatDate(app.created_at)} 提交，客服会尽快审核。通过后刷新这一页就能开始批量开套餐。
          <br />
          联系方式：<b>{app.contact}</b>
        </Meta>
      </Hero>
    )
  }
  if (!me.enabled) return <Empty title="分销暂未开放" description="开放后这里可以提交申请，成为分销商后用余额批量开套餐。" />
  return (
    <div className={css.page}>
      {app?.status === 'rejected' && (
        <Note tag="未通过" tagTone="warn">
          {app.reject_reason ? `上次申请没有通过：${app.reject_reason}` : '上次申请没有通过，可以补充信息后重新申请'}
        </Note>
      )}
      <Hero as="section" aria-label="成为分销商">
        <Sticker as="h2">成为分销商</Sticker>
        <Meta>
          审核通过后，用余额按统一的分销价批量开套餐，把链接卖给你自己的客户；每一份都能在这里续费、换链接或销毁退款。
          {me.discount_bp > 0 ? <> 现在的分销价是零售价的 <b>{(10000 - me.discount_bp) / 100}%</b>。</> : null}
        </Meta>
      </Hero>
      <ApplyForm />
    </div>
  )
}

function ApplyForm() {
  const toast = useToast()
  const apply = useApply()
  const invalidate = useInvalidateReseller()
  const [contact, setContact] = useState('')
  const [channel, setChannel] = useState('')
  const [volume, setVolume] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})

  const submit = () => {
    if (!contact.trim()) return setErrors({ contact: '联系方式要填 1–100 个字' })
    setErrors({})
    apply.mutate(
      { contact: contact.trim(), channel: channel.trim(), expected_volume: volume.trim() },
      {
        onSuccess: () => {
          toast('申请已提交，等待审核')
          void invalidate()
        },
        onError: (e) => {
          if (isApiError(e) && Object.keys(e.fields).length > 0) return setErrors(e.fields)
          toast(failureText(e, '提交失败，请稍后重试'))
          void invalidate()
        },
      },
    )
  }

  return (
    <form
      className={css.form}
      noValidate
      onSubmit={(e) => {
        e.preventDefault()
        submit()
      }}
    >
      <Input label="联系方式" placeholder="Telegram、QQ 或邮箱，方便客服联系你" value={contact} onChange={(e) => setContact(e.target.value)} error={errors.contact} maxLength={100} />
      <TextArea
        label="在哪里卖（选填）"
        rows={3}
        placeholder="如：自己的发卡网、某个群、某个店铺"
        value={channel}
        onChange={(e) => setChannel(e.target.value)}
        error={errors.channel}
        maxLength={500}
      />
      <Input label="预计销量（选填）" placeholder="如：每月 300 份" value={volume} onChange={(e) => setVolume(e.target.value)} error={errors.expected_volume} maxLength={100} />
      <Btn tone="hot" full busy={apply.isPending} onClick={submit}>
        提交申请
      </Btn>
    </form>
  )
}
