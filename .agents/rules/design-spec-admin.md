---
globs:
  - "panel/frontend/src/admin/**/*.tsx"
  - "panel/frontend/src/admin/**/*.css"
  - "panel/frontend/src/ui/**/*.tsx"
  - "panel/frontend/src/ui/**/*.css"
  - "panel/frontend/src/shell/**/*.tsx"
  - "panel/frontend/src/shell/**/*.css"
  - "panel/frontend/src/styles/**"
---

# 设计系统 · 后台独有

两端共用的在 `design-spec.md`，章节号沿用那份。

## 10. 后台独有

- 后台是管理员天天用的工具：一屏要看几十行，信息密度高于用户端；找东西靠对齐和一致的位置，动效只留状态反馈，只用 CSS 过渡（`design-spec.md` 第 13 节）。
- 内容面板里不再画框（12-06 定面板、12-25 xiaobai「去掉多余的线框」）：右侧那块圆角面板已经是一层容器，里面的区块靠间距和区块标题分开，行与行之间一条细线，不给区块再套带边框的卡片（旧的 `ui/Card`、`ui/Table` 由 `admin/Shell.module.css` 的 `--card-*`、`--table-*` 归零；Tailwind 写的区块自己别加 `border`、`ring`）。要把一组数字框成一块时用浅底色带（`bg-sunken`），不用线框。样板：仪表盘 `admin/screens/dash/parts.tsx` 的 `Panel` 与 `Kpis.tsx`。
- **列表页顶上一行**（12-25，照 Vercel 与 ReUI 的后台表格）：从左到右是搜索框（`ui` 的 `SearchField`，不传宽度，都是 240）、状态页签（`FilterTabs`，一点就切）、「筛选」按钮（次要条件收在里面，按钮上带已选个数，已选条件以标签显示在这一行下面），右端是排序或这一页的开关；次要条件只有一个时可以直接放在右端做下拉（套餐页的状态），两个以上才收进「筛选」。「筛选」怎么打开看条件多少：三个以内在按钮正下方开浮层，多了、要分组的（用户列表、批量运营）从右侧滑出抽屉；两种都是改一项就生效；新建这类主操作在页头右上角（kit `PageActions`）。筛选条、已选条件、表格之间都是 `--space-12`。浮层用 kit 的 `FilterPopover`，抽屉用 `FilterButton` 加 `FilterDrawer`，已选标签用 `ActiveFilters`（`admin/kit/ListFilter.tsx`），页面不自己写。样板：抽屉看用户列表，浮层看订单页 `billing/OrdersTab.tsx`。
- 出问题的地方要一眼找得到：仪表盘和列表里「要处理」的（离线、失败、待审核、下降）比正常状态显眼。正常状态可以上色，但不能抢过要处理的。
- **高风险一律长按**：`ConfirmModal tone="danger"` 由外框（`Shell.tsx` 包的 `HoldDangerConfirms`）自动换成长按。登记与守卫在 `panel/frontend/tests/high-risk-confirm.test.ts`：看起来危险的写接口（DELETE，或路径带删除、吊销、停用、重置、动钱字样）要登记进 `HIGH_RISK` 或写明理由登记进 `NOT_HIGH_RISK`；高风险项不是长按、长按用在清单外都红。
- **原因框只放必填的**：后台写操作不放选填的原因框（审计照样记谁、什么时候、做了什么）。要原因的只有动钱、一次处置一批人这类事后要对账的操作，那时原因必填、至少 5 个字；同一个操作只在某种模式下要原因（如关掉降级开关、高风险规则），就只在那种模式下显示原因框。
- **设置说明的上限**：设置标题 ≤ 14 字；开关说明 ≤ 30 字、输入框提示 ≤ 20 字，不超过一行；风险一句 ≤ 25 字放进确认框；前置条件只在没满足时出现；开启后才有意义的说明开启后再展开。守卫 `tests/admin-copy.test.ts`。理由：只有后台有设置页。
- 批量列表里勾不了的行留一个禁用的勾选框、悬停说原因：各行对齐，也就地说明为什么不能做。
- 列表日期、环比基数太小的写法是显示规则，在 `docs/style/display.md` 与仪表盘规则里。
