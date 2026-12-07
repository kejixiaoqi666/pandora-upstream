//! Pandora's canonical configuration boundary.
//!
//! Importers for Mihomo/Clash, Xray and sing-box will live beside this IR. They
//! must never leak source-specific structs into the runtime.

use pandora_protocol::Capabilities;

/// Configuration dialects accepted at the boundary. The runtime never stores
/// source-specific structs; an importer converts one of these dialects into
/// `PandoraConfig` and keeps the conversion report for the UI/CLI.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ConfigSource {
    Pandora,
    Mihomo,
    Xray,
    SingBox,
    Uri,
}

/// A field-level conversion note. Unknown or lossy fields must be visible to
/// the caller instead of silently disappearing during migration.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ImportNoticeKind {
    Mapped,
    Ignored,
    Unknown,
    RequiresReview,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ImportNotice {
    pub kind: ImportNoticeKind,
    pub field: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ImportReport {
    pub source: ConfigSource,
    pub notices: Vec<ImportNotice>,
}

impl ImportReport {
    pub fn new(source: ConfigSource) -> Self {
        Self {
            source,
            notices: Vec::new(),
        }
    }

    pub fn requires_review(&self) -> bool {
        self.notices
            .iter()
            .any(|notice| notice.kind == ImportNoticeKind::RequiresReview)
    }
}

/// A stable endpoint identity used by schedulers and protocol modules.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Endpoint {
    pub id: String,
    pub protocol: String,
    pub address: String,
    pub port: u16,
    pub capabilities: Capabilities,
}

/// Minimal canonical configuration used by the first skeleton milestone.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct PandoraConfig {
    pub endpoints: Vec<Endpoint>,
}

impl PandoraConfig {
    pub fn validate(&self) -> Result<(), ConfigError> {
        let mut ids = std::collections::BTreeSet::new();
        for endpoint in &self.endpoints {
            if endpoint.id.trim().is_empty() {
                return Err(ConfigError::EmptyEndpointId);
            }
            if !ids.insert(endpoint.id.as_str()) {
                return Err(ConfigError::DuplicateEndpointId);
            }
            if endpoint.protocol.trim().is_empty() {
                return Err(ConfigError::EmptyProtocol);
            }
            if endpoint.address.trim().is_empty() {
                return Err(ConfigError::EmptyAddress);
            }
            if endpoint.port == 0 {
                return Err(ConfigError::InvalidPort);
            }
        }
        Ok(())
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ConfigError {
    EmptyEndpointId,
    DuplicateEndpointId,
    EmptyProtocol,
    EmptyAddress,
    InvalidPort,
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn rejects_empty_endpoint_address() {
        let config = PandoraConfig {
            endpoints: vec![Endpoint {
                id: "example".into(),
                protocol: "test".into(),
                address: " ".into(),
                port: 443,
                capabilities: Capabilities::default(),
            }],
        };
        assert_eq!(config.validate(), Err(ConfigError::EmptyAddress));
    }

    #[test]
    fn import_report_surfaces_lossy_fields() {
        let mut report = ImportReport::new(ConfigSource::Mihomo);
        report.notices.push(ImportNotice {
            kind: ImportNoticeKind::RequiresReview,
            field: "proxy-groups[].strategy".into(),
        });
        assert!(report.requires_review());
    }
}
