//! 建 gRPC 连接：自己拨 TCP + rustls（以便用钉指纹的校验器），再交给 tonic 跑 HTTP/2。

use std::sync::Arc;
use std::time::Duration;

use anyhow::{Context, Result};
use hyper_util::rt::TokioIo;
use rustls::ClientConfig;
use tokio::net::TcpStream;
use tokio_rustls::TlsConnector;
use tonic::transport::{Channel, Endpoint, Uri};

use crate::tls::server_name;

/// 连到面板 `hostport`，TLS 用 `cfg`，证书按 `host` 校验。每次调用新建一条连接（续期后的握手一定用新证书）。
pub(crate) async fn connect(
    hostport: &str,
    host: &str,
    cfg: Arc<ClientConfig>,
    timeout: Duration,
) -> Result<Channel> {
    let sn = server_name(host)?;
    let addr = hostport.to_owned();
    // scheme 写 http：TLS 由下面的 connector 自己做，tonic 不再套一层。
    let endpoint = Endpoint::from_shared(format!("http://{hostport}"))?
        .connect_timeout(timeout)
        .tcp_nodelay(true);
    let connector = tower::service_fn(move |_: Uri| {
        let cfg = cfg.clone();
        let sn = sn.clone();
        let addr = addr.clone();
        async move {
            let tcp = TcpStream::connect(&addr).await?;
            tcp.set_nodelay(true)?;
            let tls = TlsConnector::from(cfg).connect(sn, tcp).await?;
            Ok::<_, std::io::Error>(TokioIo::new(tls))
        }
    });
    endpoint
        .connect_with_connector(connector)
        .await
        .with_context(|| format!("连接面板 {hostport} 失败"))
}
