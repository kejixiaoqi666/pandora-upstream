/** 后台外框剪影（侧栏品牌与搜索 + 导航行，主区标题 + 五格指标 + 趋势与列表卡），与 admin/index.html 里静态放的那份同形（样式在 styles/boot.css）；用户端里这个节点不显示。 */
export function BootSkeleton({ label }: { label: string }) {
  return (
    <div className="boot-skel" data-on="" role="status" aria-label={label}>
      <div className="boot-side" aria-hidden="true">
        <i className="boot-logo" />
        <i className="boot-search" />
        {Array.from({ length: 9 }, (_, i) => (
          <i key={i} className="boot-line" />
        ))}
      </div>
      <div className="boot-main" aria-hidden="true">
        <div className="boot-top" />
        <div className="boot-body">
          <div className="boot-head">
            <i className="boot-title" />
            <i className="boot-sub" />
          </div>
          <div className="boot-kpis">
            {Array.from({ length: 5 }, (_, i) => (
              <i key={i} className="boot-kpi" />
            ))}
          </div>
          <i className="boot-card boot-wide" />
          <div className="boot-pair">
            <i className="boot-card" />
            <i className="boot-card" />
          </div>
        </div>
      </div>
    </div>
  )
}
