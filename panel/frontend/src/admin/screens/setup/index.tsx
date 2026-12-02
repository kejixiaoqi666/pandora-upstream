import { href } from '../../../core/router'
import { Card, QueryView, Tag } from '../../../ui'
import { Row, RowList, SectionTitle, StatusDot } from '../../kit'
import { itemPath, itemTone, progressText, setupGroups, STATE_LABEL } from './model'
import { useSetupChecklist } from './queries'
import css from './setup.module.css'

// 上线清单：哪些配置还没做，点一下去对应页。无页签，不读 tab 与 rest，所以不声明参数；页头（标题与「?」）由外框画。
export default function Setup() {
  const checklist = useSetupChecklist()

  return (
    <div className={css.page}>
      <QueryView query={checklist} rows={6} isEmpty={(d) => d.items.length === 0} empty={<div className={css.quiet}>没有可检查的项。</div>}>
        {(list) => (
          <>
            <p className={css.progress}>{progressText(list)}</p>
            {setupGroups(list).map((g) => (
              <section key={g.level} aria-label={g.title}>
                <SectionTitle hint={g.sub}>{g.title}</SectionTitle>
                <Card flush>
                  <RowList label={g.title}>
                    {g.items.map((item) => {
                      const path = itemPath(item)
                      return (
                        <Row
                          key={item.key}
                          lead={<StatusDot tone={itemTone(item)}>{STATE_LABEL[item.state]}</StatusDot>}
                          title={item.title}
                          meta={item.hint === '' ? undefined : item.hint}
                          extra={item.level === 'optional' && item.state === 'todo' ? <Tag tone="neutral">按需开启</Tag> : undefined}
                          actions={
                            path === null ? undefined : (
                              <a className={css.go} href={href(path)}>
                                {item.state === 'done' ? '查看' : '去设置'}
                              </a>
                            )
                          }
                          align="start"
                        />
                      )
                    })}
                  </RowList>
                </Card>
              </section>
            ))}
          </>
        )}
      </QueryView>
    </div>
  )
}
