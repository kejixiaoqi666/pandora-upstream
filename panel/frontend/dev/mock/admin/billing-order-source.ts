// 后台假后端：下单来源设置 v1/settings/order-source（从 billing.ts 拆出）

import type { Json, MockResult, MockRoute } from "../types.ts";
import { err, str } from "./billing-store.ts";

// 客户端 UA 规则，限制与 Go ValidateOrderSource 同文案
const orderSource: {
  client_ua_rules: Array<{ name: string; keyword: string }>;
} = {
  client_ua_rules: [
    { name: "Clash Verge", keyword: "clash-verge" },
    { name: "Shadowrocket", keyword: "shadowrocket" },
  ],
};

const BAD_JSON = err(400, "bad_request", "请求体不是合法的 JSON");

function unknownField(
  body: Json,
  allowed: readonly string[],
): MockResult | null {
  const extra = Object.keys(body).find((k) => !allowed.includes(k));
  return extra
    ? err(400, "bad_request", `请求体包含未知字段 "${extra}"`)
    : null;
}

export const orderSourceRoutes: Readonly<Record<string, MockRoute>> = {
  "GET /v1/settings/order-source": (ctx) => {
    ctx.send(200, {
      client_ua_rules: orderSource.client_ua_rules.map((r) => ({ ...r })),
    });
  },

  "POST /v1/settings/order-source": async (ctx) => {
    const body = await ctx.body();
    if (!body) return ctx.send(BAD_JSON.status, BAD_JSON.body);
    const bad = unknownField(body, ["client_ua_rules"]);
    if (bad) return ctx.send(bad.status, bad.body);
    const raw = body.client_ua_rules;
    if (!Array.isArray(raw))
      return ctx.fail(422, "validation_failed", "请求参数校验未通过", {
        client_ua_rules: "必填",
      });
    const rules = raw.map((r) => ({
      name: str((r as Record<string, unknown>)?.name).trim(),
      keyword: str((r as Record<string, unknown>)?.keyword).trim(),
    }));
    const fields: Record<string, string> = {};
    if (rules.length > 50) fields.client_ua_rules = "客户端 UA 规则最多 50 条";
    const seen = new Set<string>();
    rules.forEach((r, i) => {
      const p = `client_ua_rules.${i}`;
      const n = [...r.name].length;
      if (n === 0) fields[`${p}.name`] = "名称必填";
      else if (n > 32) fields[`${p}.name`] = "名称最多 32 个字";
      const k = [...r.keyword].length;
      if (k < 2) fields[`${p}.keyword`] = "UA 关键字至少 2 个字";
      else if (k > 64) fields[`${p}.keyword`] = "UA 关键字最多 64 个字";
      else if (seen.has(r.keyword.toLowerCase()))
        fields[`${p}.keyword`] = "UA 关键字重复了";
      else seen.add(r.keyword.toLowerCase());
    });
    if (Object.keys(fields).length)
      return ctx.fail(422, "validation_failed", "请求参数校验未通过", fields);
    orderSource.client_ua_rules = rules;
    ctx.send(200, { client_ua_rules: rules.map((r) => ({ ...r })) });
  },
};
