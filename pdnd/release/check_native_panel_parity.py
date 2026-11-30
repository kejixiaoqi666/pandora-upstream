#!/usr/bin/env python3
"""Fail closed when the NativeCore capability and panel stable catalogs drift.

过渡期的对照（朋友版合并 P2 到 P3 之间）：节点端的能力矩阵已经改成读 nodeapi/protocols
的描述文件，面板还是自己写死一份稳定协议名单。这时候要守的是：

  - 面板的 stable schema 与下发名单 stableTypes 完全相同（面板自己的两份不漂移）；
  - 面板能下发的协议节点端都认（面板名单是节点端能力的子集）。

节点端多出来的协议只列出来、不算漂移：面板不认识的协议它不会下发。面板也改成读
nodeapi/protocols 以后（P3），名单只剩一份，这个脚本会因为找不到 stableTypes 的字面量
报 PARITY_INPUT_ERROR：到时候连同 pandora-native.yml 里调它的那一步一起删掉。
"""

from __future__ import annotations

import argparse
import json
import re
import sys
from pathlib import Path


SCHEMA_RE = re.compile(
    r'\{NodeType:\s*"([^"]+)",\s*Version:\s*1,\s*Status:\s*"stable"'
)
ALLOW_BLOCK_RE = re.compile(
    r"var stableTypes = \[\.\.\.\]string\{(?P<body>.*?)\n\}",
    re.DOTALL,
)
QUOTED_RE = re.compile(r'"([^"]+)"')


# 节点端的能力矩阵（pdnd/kernel/capabilities.go 的 NativeCapabilities）整份来自这个描述文件。
PROTOCOLS_FILE = "nodeapi/protocols/protocols.json"
CAPABILITIES_FILE = "pdnd/kernel/capabilities.go"
CAPABILITIES_SOURCE = "protocols.All()"
# 面板侧的稳定 schema 与下发名单都在纯函数包 node/protocol 的 schema.go 里。
PANEL_SCHEMA_FILE = "panel/internal/module/node/protocol/schema.go"


class ParityInputError(Exception):
    """对齐门读不到输入：文件挪了或声明方式改了，必须失败而不是静默通过。"""


def read(root: Path, relative: str) -> str:
    path = root / relative
    try:
        return path.read_text(encoding="utf-8")
    except OSError as exc:
        raise ParityInputError(f"cannot read {relative}: {exc}") from exc


def require(label: str, values: set[str], relative: str) -> set[str]:
    if not values:
        raise ParityInputError(f"{label} not found in {relative}; update this parity gate")
    return values


def native_capabilities(root: Path) -> set[str]:
    # 能力矩阵不再读描述文件时，下面比的就不是节点端真正声明的东西了。
    if CAPABILITIES_SOURCE not in read(root, CAPABILITIES_FILE):
        raise ParityInputError(
            f"{CAPABILITIES_FILE} no longer builds the matrix from {CAPABILITIES_SOURCE}; "
            "update this parity gate"
        )
    try:
        document = json.loads(read(root, PROTOCOLS_FILE))
        names = {entry["name"] for entry in document["protocols"]}
    except (ValueError, KeyError, TypeError) as exc:
        raise ParityInputError(f"cannot parse {PROTOCOLS_FILE}: {exc!r}") from exc
    return require("NativeCore capabilities", names, PROTOCOLS_FILE)


def report(label: str, values: set[str]) -> None:
    print(f"{label} ({len(values)}): {', '.join(sorted(values))}")


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--root", type=Path, default=Path(__file__).resolve().parents[2])
    args = parser.parse_args()
    root = args.root.resolve()

    try:
        capabilities = native_capabilities(root)
        panel = read(root, PANEL_SCHEMA_FILE)
        schemas = require("stable schemas", set(SCHEMA_RE.findall(panel)), PANEL_SCHEMA_FILE)
        match = ALLOW_BLOCK_RE.search(panel)
        if not match:
            raise ParityInputError(f"stableTypes declaration not found in {PANEL_SCHEMA_FILE}")
        allowlist = require(
            "stableTypes entries", set(QUOTED_RE.findall(match.group("body"))), PANEL_SCHEMA_FILE
        )
    except ParityInputError as exc:
        print(f"PARITY_INPUT_ERROR {exc}", file=sys.stderr)
        return 2

    report("NativeCore capabilities", capabilities)
    report("Panel stable schemas", schemas)
    report("Serving allowlist", allowlist)

    failed = False
    if schemas != allowlist:
        failed = True
        print(
            "DRIFT panel schemas -> serving allowlist: "
            f"missing={sorted(schemas - allowlist)} extra={sorted(allowlist - schemas)}",
            file=sys.stderr,
        )
    unsupported = allowlist - capabilities
    if unsupported:
        failed = True
        print(
            f"DRIFT serving allowlist -> capabilities: unsupported by NativeCore={sorted(unsupported)}",
            file=sys.stderr,
        )
    if failed:
        return 1

    node_only = capabilities - allowlist
    if node_only:
        report("NativeCore only (the panel does not serve these yet)", node_only)
    print("NATIVE_PANEL_PARITY_OK")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
