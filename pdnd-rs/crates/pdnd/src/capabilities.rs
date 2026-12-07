//! `--capabilities` 能力矩阵与 `--self-check` 自检（Go `kernel/capabilities.go`、`kernel/selfcheck.go`）。
//!
//! JSON 字段名、顺序、omitempty、两格缩进与退出码同 Go。内容不照抄 Go 的 `nodeapi/protocols/protocols.json`：
//! Rust 版只列已实现且验收过的协议与 feature（fraw 两种模式都已与 Go 客户端互通；vless 去掉 reality-h3-experimental，
//! 因为没有 REALITY-QUIC；anytls 去掉 REALITY 相关项，因为 REALITY 版 anytls 没测过）。
//! 每项的依据见 mid-b-d10 结果文件的能力对照表；测试保证这里的名字都是 Go 矩阵的子集。

use std::io::Write;

use serde::Serialize;

/// 一个协议的能力面（同 Go `Capability`）。
#[derive(Debug, Clone, Serialize, PartialEq, Eq)]
pub struct Capability {
    pub protocol: &'static str,
    pub status: &'static str,
    #[serde(skip_serializing_if = "<[_]>::is_empty")]
    pub networks: &'static [&'static str],
    #[serde(skip_serializing_if = "<[_]>::is_empty")]
    pub security: &'static [&'static str],
    #[serde(skip_serializing_if = "<[_]>::is_empty")]
    pub features: &'static [&'static str],
    #[serde(skip_serializing_if = "<[_]>::is_empty")]
    pub boundaries: &'static [&'static str],
}

const fn cap(
    protocol: &'static str,
    networks: &'static [&'static str],
    security: &'static [&'static str],
    features: &'static [&'static str],
    boundaries: &'static [&'static str],
) -> Capability {
    Capability {
        protocol,
        status: "stable",
        networks,
        security,
        features,
        boundaries,
    }
}

const V2_NETS: &[&str] = &[
    "tcp",
    "ws",
    "httpupgrade",
    "grpc",
    "h2",
    "xhttp",
    "xhttp-h3",
    "mkcp",
];

/// Rust 版能力矩阵，顺序同 Go protocols.json。
pub const CAPABILITIES: &[Capability] = &[
    // Go 的 status 是 stable-with-experimental-features，实验项 reality-h3-experimental 没做，故为 stable
    cap(
        "vless",
        V2_NETS,
        &["none", "tls", "reality"],
        &[
            "xhttp-stream",
            "xhttp-packet",
            "xudp-mux",
            "http2",
            "http3",
            "grpc-gzip",
            "udp-forward",
            "xtls-rprx-vision",
            "xtls-rprx-vision-xudp",
            "reality-dest-fallback",
        ],
        &[
            "external-reality-xhttp-h3-unverified",
            "reality-xhttp-h3-requires-explicit-opt-in",
        ],
    ),
    cap(
        "vmess",
        V2_NETS,
        &["none", "zero", "aes-128-gcm", "chacha20-poly1305", "auto"],
        &[
            "mux",
            "xhttp-stream",
            "xhttp-packet",
            "http2",
            "http3",
            "grpc-gzip",
        ],
        &[],
    ),
    cap(
        "trojan",
        &["tcp", "ws", "httpupgrade", "grpc", "h2", "mkcp"],
        &["tls", "reality"],
        &[
            "http2",
            "grpc-gzip",
            "reality-tcp",
            "udp-forward",
            "reality-dest-fallback",
            "probe-fallback",
        ],
        &[],
    ),
    cap(
        "shadowsocks",
        &["tcp", "udp"],
        &[],
        &["classic-aead", "2022-aead", "2022-multi-user"],
        &["2022-chacha20-poly1305-rejected"],
    ),
    cap(
        "hysteria2",
        &["udp"],
        &[],
        &["quic", "obfs", "udp-forward"],
        &[],
    ),
    cap(
        "tuic",
        &["udp"],
        &[],
        &["quic", "congestion-control", "udp-forward"],
        &[],
    ),
    // REALITY 版 anytls 没有实测（mihomo 不支持），先不列 reality / reality-tcp / reality-dest-fallback
    cap(
        "anytls",
        &["tcp"],
        &["tls"],
        &["tls", "multiplex", "udp-over-tcp", "probe-fallback"],
        &[],
    ),
    cap(
        "socks",
        &["tcp", "udp"],
        &[],
        &["socks4", "socks4a", "socks5", "udp-associate"],
        &[],
    ),
    cap(
        "http",
        &["tcp"],
        &[],
        &["http-connect", "http-forward"],
        &[],
    ),
    cap(
        "naive",
        &["tcp"],
        &[],
        &["https-connect", "probe-fallback"],
        &[],
    ),
    cap("shadowtls", &["tcp"], &[], &["shadowtls-v3"], &[]),
    cap("mieru", &["tcp", "udp"], &[], &["native-listener"], &[]),
    cap(
        "juicity",
        &["udp"],
        &[],
        &["quic", "tcp-forward", "udp-forward"],
        &[],
    ),
    cap(
        "hy3",
        &["udp"],
        &["tls"],
        &[
            "quic",
            "hy3-turbo",
            "hy3-masque",
            "fec",
            "mp",
            "portpool",
            "obfs2",
            "tcp-fallback",
            "adaptive-cc",
            "udp-forward",
        ],
        &["masque-rfc9298-subset", "client-turbo-only"],
    ),
    cap(
        "fless",
        &["tcp"],
        &["reality"],
        &[
            "anytls",
            "udp-over-tcp",
            "carrier-ftps",
            "carrier-webdav",
            "carrier-direct",
            "asymmetric",
            "downlink-migration",
        ],
        &["port-443-only", "relay-not-in-panel-v1"],
    ),
    // 媒体模式（srtp-media-vp8）与 Go 客户端互通验收过（https / websocket，peer 与出站）
    cap(
        "fraw",
        &["tcp", "udp"],
        &["tls", "dtls"],
        &[
            "webrtc-datachannel",
            "signaling-https",
            "signaling-websocket",
            "preshared-https",
            "udp-over-datachannel",
            "srtp-media-vp8",
        ],
        &[
            "media-needs-fraw_media_v1",
            "media-not-playable-video",
            "media-no-preshared",
            "no-nat-1to1",
        ],
    ),
];

/// 能力矩阵外壳（同 Go `NativeCapabilityReport`）。
#[derive(Debug, Serialize)]
pub struct CapabilityReport {
    pub kernel: &'static str,
    pub capabilities: &'static [Capability],
}

pub fn capability_report() -> CapabilityReport {
    CapabilityReport {
        kernel: KERNEL,
        capabilities: CAPABILITIES,
    }
}

const KERNEL: &str = "pandora-native";

/// 按协议名取能力，认面板别名 "ss"（同 Go `NativeCapabilityFor`）。
pub fn capability_for(protocol: &str) -> Option<&'static Capability> {
    let p = protocol.trim().to_ascii_lowercase();
    let p = if p == "ss" { "shadowsocks" } else { p.as_str() };
    CAPABILITIES.iter().find(|c| c.protocol == p)
}

/// 自检结果（同 Go `NativeSelfCheckReport`）。
#[derive(Debug, Serialize, PartialEq, Eq)]
pub struct SelfCheckReport {
    pub kernel: &'static str,
    pub status: &'static str,
    pub capability_count: usize,
    pub registered_adapters: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub missing_capabilities: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub unexpected_adapters: Vec<String>,
}

/// 拿内核协议表与能力矩阵对照：矩阵里有、内核装不了的是 missing；内核能装、矩阵没列的是 unexpected（别名 ss 放过）。不开任何端口。
pub fn self_check_with(registry: &[&str]) -> SelfCheckReport {
    let mut registered: Vec<String> = registry
        .iter()
        .map(|p| p.trim().to_ascii_lowercase())
        .collect();
    registered.sort();
    registered.dedup();
    let missing: Vec<String> = CAPABILITIES
        .iter()
        .filter(|c| !registered.iter().any(|r| r == c.protocol))
        .map(|c| c.protocol.to_owned())
        .collect();
    let unexpected: Vec<String> = registered
        .iter()
        .filter(|r| *r != "ss" && capability_for(r).is_none())
        .cloned()
        .collect();
    let ok = missing.is_empty() && unexpected.is_empty();
    SelfCheckReport {
        kernel: KERNEL,
        status: if ok { "ok" } else { "failed" },
        capability_count: CAPABILITIES.len(),
        registered_adapters: registered,
        missing_capabilities: missing,
        unexpected_adapters: unexpected,
    }
}

pub fn self_check() -> SelfCheckReport {
    self_check_with(pdnd_kernel::PROTOCOLS)
}

/// 同 Go `json.Encoder` + `SetIndent("", "  ")`：两格缩进，末尾换行。
pub fn write_json<T: Serialize>(out: &mut dyn Write, v: &T) -> std::io::Result<()> {
    serde_json::to_writer_pretty(&mut *out, v)?;
    out.write_all(b"\n")
}
