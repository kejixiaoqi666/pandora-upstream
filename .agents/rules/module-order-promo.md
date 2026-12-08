---
globs:
  - "panel/internal/module/promo/**"
---

# 优惠券模块

- 优惠券（promo）：
  - 流量重置单不收券（用户 10-14 定）：rejection `ErrCouponNotForReset`「流量重置不能使用优惠码」由 order 对重置单直接回，promo 的 `apply` 不认订单种类。
  - 没有用户端券试算接口（用户端金额全走 `v1/me/checkout/quote`）；promo 的 `CatalogReader` 只剩 `MissingPlans`。
  - 删券（`service/delete.go`，`DELETE /coupons/:id`、预检 `GET /coupons/:id/delete-preview`）：在保存点里试删，没被订单或核销记录引用的物理删除（`coupon_plans` 级联）；外键拦下的软删：`deleted_at` / `deleted_by` 并停用，订单与核销明细照常显示原代码，软删的券仍占着券码。预检用同一条 DELETE 试删再撤回，返回删除方式、核销记录数与其中仍有效的数。列表 `deleted=1` 只列已删除的，带删除时间与删除人邮箱。已删除的券不能再改、不能再删（`ErrCouponDeleted`）。
