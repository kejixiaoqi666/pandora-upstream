//! Stable protocol-facing contracts for Pandora Core.
//!
//! This crate intentionally contains no concrete VLESS/REALITY implementation yet.
//! The first milestone freezes the vocabulary, capability model and module
//! registry before adding wire-level code.

/// A protocol's externally visible identity.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ProtocolMetadata {
    /// Stable identifier used by the canonical Pandora configuration.
    pub id: &'static str,
    pub name: &'static str,
    pub version: &'static str,
    pub capabilities: Capabilities,
}

/// Capabilities used by the scheduler instead of protocol-name conditionals.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct Capabilities {
    pub stream: bool,
    pub datagram: bool,
    pub tls: bool,
    pub reality: bool,
    pub multiplex: bool,
    pub sniffing: bool,
    pub ipv4: bool,
    pub ipv6: bool,
    pub inbound: bool,
    pub outbound: bool,
}

/// Versioned category for errors crossing module boundaries.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ErrorKind {
    Config,
    Resolve,
    Connect,
    Transport,
    Tls,
    Authentication,
    Protocol,
    Routing,
    Dns,
    Resource,
    Timeout,
    RemoteReset,
}

/// A protocol implementation exposes metadata before it exposes sessions.
///
/// The trait deliberately does not contain an async session ABI yet. Session
/// ownership, cancellation and transport borrowing are being frozen in the
/// protocol standard first; keeping this registry metadata-only prevents every
/// future protocol from inheriting a premature runtime dependency.
pub trait ProtocolModule: Send + Sync {
    fn metadata(&self) -> &'static ProtocolMetadata;
}

/// Errors raised while assembling the module registry.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum RegistryError {
    EmptyId,
    DuplicateId,
}

/// Runtime registry used by the scheduler and diagnostics.
///
/// Registration is explicit and deterministic. A duplicate identifier is an
/// error instead of silently replacing a module, so a bad build cannot change
/// protocol selection order by accident.
#[derive(Default)]
pub struct ProtocolRegistry {
    modules: Vec<Box<dyn ProtocolModule>>,
}

impl ProtocolRegistry {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn register<M>(&mut self, module: M) -> Result<(), RegistryError>
    where
        M: ProtocolModule + 'static,
    {
        let metadata = module.metadata();
        if metadata.id.trim().is_empty() {
            return Err(RegistryError::EmptyId);
        }
        if self.contains(metadata.id) {
            return Err(RegistryError::DuplicateId);
        }
        self.modules.push(Box::new(module));
        Ok(())
    }

    pub fn contains(&self, id: &str) -> bool {
        self.modules.iter().any(|module| module.metadata().id == id)
    }

    pub fn get(&self, id: &str) -> Option<&dyn ProtocolModule> {
        self.modules
            .iter()
            .find(|module| module.metadata().id == id)
            .map(|module| module.as_ref())
    }

    pub fn len(&self) -> usize {
        self.modules.len()
    }

    pub fn is_empty(&self) -> bool {
        self.modules.is_empty()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    struct TestModule;

    static TEST_METADATA: ProtocolMetadata = ProtocolMetadata {
        id: "test",
        name: "Test",
        version: "0.1",
        capabilities: Capabilities {
            stream: true,
            datagram: false,
            tls: false,
            reality: false,
            multiplex: false,
            sniffing: false,
            ipv4: false,
            ipv6: false,
            inbound: false,
            outbound: true,
        },
    };

    impl ProtocolModule for TestModule {
        fn metadata(&self) -> &'static ProtocolMetadata {
            &TEST_METADATA
        }
    }

    #[test]
    fn capability_defaults_are_conservative() {
        let capabilities = Capabilities::default();
        assert!(!capabilities.stream);
        assert!(!capabilities.reality);
        assert!(!capabilities.outbound);
    }

    #[test]
    fn registry_rejects_duplicate_protocol_ids() {
        let mut registry = ProtocolRegistry::new();
        registry.register(TestModule).expect("first registration");
        assert_eq!(
            registry.register(TestModule),
            Err(RegistryError::DuplicateId)
        );
        assert_eq!(registry.len(), 1);
        assert!(registry.get("test").is_some());
    }
}
