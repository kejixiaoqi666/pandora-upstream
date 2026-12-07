//! Pandora Core runtime skeleton.
//!
//! The runtime owns lifecycle and scheduling. Protocol modules only expose
//! capabilities and session operations through the protocol contract.

use pandora_config::PandoraConfig;
use pandora_protocol::{ProtocolModule, ProtocolRegistry, RegistryError};

#[derive(Default)]
pub struct Core {
    config: PandoraConfig,
    protocols: ProtocolRegistry,
}

impl Core {
    pub fn new(config: PandoraConfig) -> Result<Self, pandora_config::ConfigError> {
        config.validate()?;
        Ok(Self {
            config,
            protocols: ProtocolRegistry::new(),
        })
    }

    pub fn endpoint_count(&self) -> usize {
        self.config.endpoints.len()
    }

    /// Register a protocol before opening sessions. Keeping registration on
    /// the core makes startup deterministic and gives the control plane a
    /// single place to report supported capabilities.
    pub fn register_protocol<M>(&mut self, module: M) -> Result<(), RegistryError>
    where
        M: ProtocolModule + 'static,
    {
        self.protocols.register(module)
    }

    pub fn protocol_count(&self) -> usize {
        self.protocols.len()
    }

    pub fn supports_protocol(&self, id: &str) -> bool {
        self.protocols.contains(id)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use pandora_protocol::{Capabilities, ProtocolMetadata};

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
            ipv4: true,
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
    fn creates_empty_core() {
        let core = Core::new(PandoraConfig::default()).expect("empty config is valid");
        assert_eq!(core.endpoint_count(), 0);
    }

    #[test]
    fn core_exposes_registered_protocol_capabilities() {
        let mut core = Core::new(PandoraConfig::default()).expect("empty config is valid");
        core.register_protocol(TestModule).expect("registration");
        assert_eq!(core.protocol_count(), 1);
        assert!(core.supports_protocol("test"));
    }
}
