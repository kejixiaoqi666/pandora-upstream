// 来源网络类型的中文名，后台各页只用这一张表，运维在访问日志、溯源、聚类、节点防御、IP 情报、风控里看到的是同一个词。
// 后端有两套代号：geoip.NetworkKind（residential、datacenter、education、mobile、private、loopback，空串是判不出来）
// 与节点防御按 ASN 表 + ip2region 的归类（isp、datacenter、scanner、tor、education、mobile、private、unknown）。
// residential 与 isp 说的都是家里、单位拉的宽带，叫同一个名字。
export const NETWORK_KIND_LABEL: Readonly<Record<string, string>> = {
  residential: '住宅宽带',
  isp: '住宅宽带',
  mobile: '移动网络',
  datacenter: '机房',
  education: '教育网',
  scanner: '扫描器',
  tor: 'Tor 出口',
  private: '内网',
  loopback: '本机',
  unknown: '未识别',
}
