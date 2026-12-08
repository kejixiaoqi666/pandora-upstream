---
globs:
  - "panel/internal/module/node/service/server_region*.go"
  - "panel/internal/module/node/service/regions*.go"
  - "panel/internal/module/node/service/servers*.go"
  - "panel/internal/module/node/service/enroll*.go"
  - "panel/internal/module/node/handler/dto_inventory_servers.go"
---

# 节点模块：服务器地区

属于 `module-node-inventory.md`「服务状态与运行态」。

- 服务器地区分开存（迁移 00189，显示规范「旗 + MY 马来西亚」）：`servers.region_code`（ISO 两位，认不出为 NULL）与 `servers.city`（空串为没有，≤64 字）；库里 `servers_region_shape` 钉住没代码就没城市。旧的自由文本 `servers.region` 留在库里只给 00189 的 Down 还原用，代码不读不写，下一个版本另写迁移删掉。
  - 规整只有 `parseServerRegion`（`service/server_region.go`）：空白按 Unicode 空白折叠（含不换行空格、全角空格，SQL 侧把 `unicode.IsSpace` 全集写进正则）；首词是正式两位代码（UK 记 GB）→ 代码，否则按中英文国家名取最长前缀（英文要落在词边界，India 不吃 Indiana）；剩下的去首尾分隔符；首词是代码时后面照写的整段就是城市，不再动（「US New York City」→ New York City，「CN 广东省 深圳市」→ 广东省 深圳市，Down 拼回的「代码 城市」再 Up 不丢字，12-01 定）；按国家名认出来的，全是汉字的多段只留最后一段，否则去掉打头的州 / 省英文名（「United States California Los Angeles」→ US / Los Angeles）；城市就是国家本身（「Hong Kong」）不存。三张表（代码、国家名、州名）与 00189 的回填逐条一致，`TestServerRegionTablesMatchMigration` 钉住，改一边改另一边；同一批输入在 `TestParseServerRegion` 与 `db/migrations` 的 `TestServerRegionBackfill` 各钉一份。
  - 后台写（`CreateServer` / `PatchServer`）经 `serverRegionResolve`：请求体照旧收 `region` 文本（前端表单是一个文本框），另收 `region_code` + `city`，给了就以它们为准（PATCH 只给城市沿用原代码，清代码连城市一起清）；认不出的文本 422 标 `region`（不静默丢掉），非正式代码标 `region_code`，有城市没代码、控制字符、超长标 `city`。PATCH 的地区要按锁住的行合并，在事务里算。
  - 接口：服务器 DTO 返回 `region_code`（null）与 `city`（""），没有 `region`；节点列表与详情另返回 `region_code`（= `country_code`）与 `city`（所在服务器的城市，只在服务器 `region_code` 与节点 `country_code` 相同时给，`service/node_list.go` 的 `nodeCity`），`country_code` 照旧（订阅、表单在用）。
- 接入时按公网 IP 回填还没有地区（`region_code` 为空）的服务器：`regionText`（`service/geo.go`）拼国家、省 / 州、城市（相邻两段相同只留一段），再经 `parseServerRegion` 规整成代码与城市（`repo.FillServerRegionIfEmpty`，推进 row_version）；认不出国家就不填。
