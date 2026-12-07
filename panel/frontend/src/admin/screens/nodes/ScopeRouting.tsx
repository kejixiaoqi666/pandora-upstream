import { PlusSignIcon } from "@hugeicons-pro/core-stroke-rounded";
import { useState, type ReactNode } from "react";
import { Button, Menu, Table, useToast } from "../../../ui";
import {
  outboundToRow,
  routeToRow,
  rowsToOutbounds,
  rowsToRoutes,
  rulesUsing,
  type OutboundRow,
  type RuleRow,
} from "./logic";
import { AddRuleButton, RuleRows } from "./NodeRouting";
import { OutboundFields } from "./OutboundFields";
import {
  SEND_THROUGH,
  groupMembersOf,
  outboundKindLabel,
} from "./outbound-proxy";
import css from "./routing.module.css";
import n from "./nodes.module.css";
import type { Outbound, Route } from "./schemas";
import { outboundAddress } from "./routing";

export interface RoutingPayload {
  outbounds: Array<{ tag: string; type: string; settings: unknown }>;
  routes: ReturnType<typeof rowsToRoutes>["routes"];
}

/** 出站表的一行：内置的 direct / block 没有 index，不能删 */
interface OutboundItem {
  key: string;
  tag: string;
  type: string;
  address: string;
  index: number | null;
}

const emptyDraft = (): OutboundRow => ({
  tag: "",
  type: "socks",
  settings: "{}",
});

export function ScopeRoutingEditor({
  outbounds: initialOutbounds,
  routes: initialRoutes,
  references = [],
  emptyHint,
  busy,
  formError,
  publishLabel,
  actions,
  onSubmit,
}: {
  outbounds: readonly Outbound[];
  routes: readonly Route[];
  /** 其他范围可以引用的出站（[tag, 显示名]），如路由组规则可以指向全局出站 */
  references?: ReadonlyArray<readonly [string, string]>;
  emptyHint: string;
  busy: boolean;
  formError: string | null;
  publishLabel: string;
  /** 发布行最右侧的按钮（路由组的「改名」「删除路由组」） */
  actions?: ReactNode;
  onSubmit: (payload: RoutingPayload) => void;
}) {
  const toast = useToast();
  const [initial] = useState(() => ({
    rules: initialRoutes.map(routeToRow),
    outbounds: initialOutbounds.map(outboundToRow),
  }));
  const [rules, setRules] = useState<RuleRow[]>(initial.rules);
  const [outbounds, setOutbounds] = useState<OutboundRow[]>(initial.outbounds);
  const [ruleErrors, setRuleErrors] = useState<Record<number, string>>({});
  const [outErrors, setOutErrors] = useState<Record<number, string>>({});
  const [adding, setAdding] = useState(false);
  const [draft, setDraft] = useState<OutboundRow>(emptyDraft);
  const [draftError, setDraftError] = useState<string | null>(null);
  const dirty =
    JSON.stringify({ rules, outbounds }) !== JSON.stringify(initial);

  const own = outbounds
    .filter((o) => o.tag.trim())
    .map((o): [string, string] => [
      o.tag.trim(),
      `${o.tag.trim()} · ${outboundKindLabel(o.type, o.settings)}`,
    ]);
  const ownKeys = new Set(own.map(([t]) => t));
  const tags: Array<readonly [string, string]> = [
    ["direct", "直连 direct"],
    ["block", "拦截 block"],
    ...own,
    ...references.filter(([t]) => !ownKeys.has(t)),
  ];

  const submit = () => {
    const r = rowsToRoutes(rules);
    const o = rowsToOutbounds(outbounds);
    setRuleErrors(r.errors);
    setOutErrors(o.errors);
    if (Object.keys(r.errors).length || Object.keys(o.errors).length) return;
    onSubmit({ outbounds: o.outbounds, routes: r.routes });
  };

  const removeOutbound = (i: number) => {
    const tag = outbounds[i]!.tag;
    const used = rulesUsing(rules, tag);
    if (used)
      return toast(
        `还有 ${used} 条规则指向「${tag}」，先把这些规则改到别的出站`,
        "danger",
      );
    setOutbounds(outbounds.filter((_, j) => j !== i));
    setOutErrors({});
  };

  /** 就地表单提交：新行拼到最后，用 rowsToOutbounds 校验那一行，没错才收起 */
  const addOutbound = () => {
    const next = [...outbounds, draft];
    const at = next.length - 1;
    const error = rowsToOutbounds(next).errors[at];
    if (error) return setDraftError(error);
    setOutbounds(
      next.map((o, j) => (j === at ? { ...o, tag: o.tag.trim() } : o)),
    );
    setOutErrors({});
    setDraft(emptyDraft());
    setDraftError(null);
    setAdding(false);
  };

  /** 出站行的地址列：settings 是 JSON 文本，先解析；解析失败按没有地址显示 */
  const addressOf = (o: OutboundRow) => {
    try {
      const settings: unknown = JSON.parse(o.settings);
      if (o.type === "group")
        return (
          groupMembersOf(settings as Record<string, unknown>).join(" → ") || "—"
        );
      if (o.type === "direct") {
        const ip = (settings as Record<string, unknown>)?.[SEND_THROUGH];
        return typeof ip === "string" && ip ? `源 IP ${ip}` : "—";
      }
      return outboundAddress(settings);
    } catch {
      return "—";
    }
  };

  return (
    <div className={css.page}>
      <section className={css.section} aria-label="出站">
        <div className={css.sectionHead}>
          <h3 className={css.sectionTitle}>出站</h3>
          <span className={css.spacer} />
          <Button
            size="sm"
            icon={PlusSignIcon}
            disabled={busy}
            onClick={() => (
              setDraft(emptyDraft()),
              setDraftError(null),
              setAdding(true)
            )}
          >
            添加出站
          </Button>
        </div>
        <div className={n.mobileScroll}>
          <Table<OutboundItem>
            label="出站"
            overflowVisible
            rowKey={(o) => o.key}
            rows={[
              {
                key: "direct",
                tag: "direct",
                type: "直连",
                address: "—",
                index: null,
              },
              {
                key: "block",
                tag: "block",
                type: "拦截",
                address: "—",
                index: null,
              },
              ...outbounds.map((o, i): OutboundItem => ({
                key: `o${i}`,
                tag: o.tag,
                type: outboundKindLabel(o.type, o.settings),
                address: addressOf(o),
                index: i,
              })),
            ]}
            columns={[
              {
                key: "tag",
                header: "标签",
                width: "180px",
                render: (o) => (
                  <>
                    <span className={css.tag} title={o.tag}>
                      {o.tag}
                    </span>
                    {o.index !== null && outErrors[o.index] && (
                      <div className={n.error}>{outErrors[o.index]}</div>
                    )}
                  </>
                ),
              },
              {
                key: "type",
                header: "类型",
                width: "120px",
                render: (o) => o.type,
              },
              {
                key: "address",
                header: "地址",
                render: (o) => <span className={css.address}>{o.address}</span>,
              },
              {
                key: "op",
                header: "",
                width: "64px",
                align: "right",
                render: (o) => {
                  if (o.index === null)
                    return <span className={css.builtinText}>内置</span>;
                  const i = o.index;
                  const used = rulesUsing(rules, o.tag.trim());
                  return (
                    <Menu
                      label={`出站 ${o.tag} 的操作`}
                      triggerLabel={`出站 ${o.tag} 的操作`}
                      triggerClassName={css.menuTrigger}
                      trigger={<span aria-hidden="true">⋯</span>}
                      align="end"
                      entries={[
                        {
                          key: "delete",
                          label: "删除",
                          danger: used === 0,
                          disabled: busy || used > 0,
                          hint:
                            used > 0 ? `还有 ${used} 条规则指向它` : undefined,
                          onSelect: () => removeOutbound(i),
                        },
                      ]}
                    />
                  );
                },
              },
            ]}
          />
        </div>
        {adding && (
          <div className={css.addForm}>
            <OutboundFields
              row={draft}
              disabled={busy}
              error={draftError ?? undefined}
              onChange={(patch) => (
                setDraft({ ...draft, ...patch }),
                setDraftError(null)
              )}
            />
            <div className={css.addActions}>
              <Button size="sm" onClick={addOutbound}>
                添加
              </Button>
              <Button
                size="sm"
                variant="text"
                onClick={() => (setAdding(false), setDraftError(null))}
              >
                取消
              </Button>
            </div>
          </div>
        )}
      </section>

      <section className={css.section} aria-label="规则">
        <div className={css.sectionHead}>
          <h3 className={css.sectionTitle}>规则</h3>
          <span className={css.sectionHint}>自上而下，命中即停</span>
          <span className={css.spacer} />
          <AddRuleButton rows={rules} disabled={busy} onChange={setRules} />
        </div>
        <RuleRows
          rows={rules}
          errors={ruleErrors}
          outbounds={tags}
          disabled={busy}
          onChange={setRules}
          emptyHint={emptyHint}
          inlineAdd={false}
        />
      </section>

      {formError && <div className={n.errorBox}>{formError}</div>}
      <div className={css.publishRow}>
        <Button
          variant="primary"
          busy={busy}
          disabled={!dirty}
          onClick={submit}
        >
          {publishLabel}
        </Button>
        {dirty && <span className={css.dirtyNote}>有未发布的修改</span>}
        <span className={css.spacer} />
        {actions}
      </div>
    </div>
  );
}
