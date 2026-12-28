import { PlusSignIcon } from "@hugeicons-pro/core-stroke-rounded";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { useSaveSection } from "../../../components/ui/save-scope";
import type { SaveResult } from "../../../components/ui/save-scope-logic";
import { EMPTY_VALUE } from "../../../core/format";
import { Button, Menu, Modal, Table, useToast } from "../../../ui";
import { changedRows, outboundToRow, routeToRow, rowsToOutbounds, rowsToRoutes, rulesUsing, type OutboundRow, type RuleRow } from './routing'
import { AddRuleButton, RuleRows } from "./NodeRouting";
import { OutboundFields } from "./OutboundFields";
import {
  SEND_THROUGH,
  groupMembersOf,
  outboundKindLabel,
} from "./outbound-proxy";
import css from "./routing.module.css";
import n from "./nodes.module.css";
import type { Outbound, Route } from './routing-schemas'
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
  /** 页底的按钮（路由组的「改名」「删除路由组」） */
  actions?: ReactNode;
  /** 确认并发布；false = 取消了或没发成，改动留着 */
  onSubmit: (payload: RoutingPayload) => Promise<SaveResult>;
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
  const errorBox = useRef<HTMLDivElement>(null);

  // 发布按钮浮在底部，后端退回的原因可能在屏幕外：滚过去给人看见
  useEffect(() => {
    if (formError) errorBox.current?.scrollIntoView({ block: "center" });
  }, [formError]);

  const reset = () => {
    setRules(initial.rules);
    setOutbounds(initial.outbounds);
    setRuleErrors({});
    setOutErrors({});
  };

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

  const submit = async () => {
    const r = rowsToRoutes(rules);
    const o = rowsToOutbounds(outbounds);
    setRuleErrors(r.errors);
    setOutErrors(o.errors);
    if (Object.keys(r.errors).length || Object.keys(o.errors).length)
      return false;
    return onSubmit({ outbounds: o.outbounds, routes: r.routes });
  };

  useSaveSection({
    count:
      changedRows(initial.rules, rules) +
      changedRows(initial.outbounds, outbounds),
    save: submit,
    reset,
  });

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

  /** 弹窗里点「添加」：新行拼到最后，用 rowsToOutbounds 校验那一行，没错才关 */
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
          groupMembersOf(settings as Record<string, unknown>).join(" → ") || EMPTY_VALUE
        );
      if (o.type === "direct") {
        const ip = (settings as Record<string, unknown>)?.[SEND_THROUGH];
        return typeof ip === "string" && ip ? `源 IP ${ip}` : EMPTY_VALUE;
      }
      return outboundAddress(settings);
    } catch {
      return EMPTY_VALUE;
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
            fixedLayout
            rowKey={(o) => o.key}
            rows={[
              {
                key: "direct",
                tag: "direct",
                type: "直连",
                address: EMPTY_VALUE,
                index: null,
              },
              {
                key: "block",
                tag: "block",
                type: "拦截",
                address: EMPTY_VALUE,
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

      {formError && (
        <div ref={errorBox} role="alert" className={n.errorBox}>
          {formError}
        </div>
      )}
      {actions && <div className={css.scopeActions}>{actions}</div>}

      {adding && (
        <Modal
          open
          onClose={() => setAdding(false)}
          size={640}
          title="添加出站"
          actions={
            <>
              <Button
                size="dialog"
                variant="text"
                onClick={() => setAdding(false)}
              >
                取消
              </Button>
              <Button size="dialog" variant="primary" onClick={addOutbound}>
                添加
              </Button>
            </>
          }
        >
          <OutboundFields
            row={draft}
            disabled={busy}
            error={draftError ?? undefined}
            onChange={(patch) => (
              setDraft({ ...draft, ...patch }),
              setDraftError(null)
            )}
          />
        </Modal>
      )}
    </div>
  );
}
