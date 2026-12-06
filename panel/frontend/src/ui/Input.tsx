import { forwardRef, type CSSProperties, type InputHTMLAttributes, type TextareaHTMLAttributes } from 'react'
import { cx } from './cx'
import { Field, hasError, useFieldIds, type FieldControlProps } from './Field'
import css from './control.module.css'

interface Shared extends FieldControlProps {
  mono?: boolean
  /** 外层字段容器的 className */
  fieldClassName?: string
}

export interface InputProps extends Omit<InputHTMLAttributes<HTMLInputElement>, 'size'>, Shared {
  size?: 'md' | 'sm'
  /** 框内右侧的单位（如「次/小时」「秒」「GB」）：单位写在这里，不写进说明文字（12-06 设置说明规则） */
  suffix?: string
}

export const Input = forwardRef<HTMLInputElement, InputProps>(function Input(
  { label, hint, error, status, mono, size = 'md', suffix, fieldClassName, id, className, ...rest },
  ref,
) {
  const { controlId, messageId } = useFieldIds(id)
  const described = [hasError(error) || hint != null ? messageId : null, suffix ? `${controlId}-unit` : null].filter(Boolean).join(' ')
  const input = (
    <input
      ref={ref}
      id={controlId}
      aria-invalid={hasError(error) || undefined}
      aria-describedby={described || undefined}
      className={cx(css.control, size === 'sm' && css.sm, mono && css.mono, className)}
      {...rest}
    />
  )
  return (
    <Field label={label} hint={hint} error={error} status={status} controlId={controlId} messageId={messageId} className={fieldClassName}>
      {suffix ? (
        // 单位叠在框内右侧，输入框右边留出单位的宽度（按字数估，中文一字 1em）
        <span className={css.affix} style={{ '--unit-len': suffix.length } as CSSProperties}>
          {input}
          <span id={`${controlId}-unit`} className={css.unit}>
            {suffix}
          </span>
        </span>
      ) : (
        input
      )}
    </Field>
  )
})

export interface TextAreaProps extends TextareaHTMLAttributes<HTMLTextAreaElement>, Shared {}

export const TextArea = forwardRef<HTMLTextAreaElement, TextAreaProps>(function TextArea(
  { label, hint, error, status, mono, fieldClassName, id, className, ...rest },
  ref,
) {
  const { controlId, messageId } = useFieldIds(id)
  return (
    <Field label={label} hint={hint} error={error} status={status} controlId={controlId} messageId={messageId} className={fieldClassName}>
      <textarea
        ref={ref}
        id={controlId}
        aria-invalid={hasError(error) || undefined}
        aria-describedby={hasError(error) || hint != null ? messageId : undefined}
        className={cx(css.control, css.area, mono && css.mono, className)}
        {...rest}
      />
    </Field>
  )
})
