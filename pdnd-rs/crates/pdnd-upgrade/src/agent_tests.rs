//! 节点进程侧：回环上的假发布服务器（allow_http 只给测试，同 Go 的验收开关）。

use std::net::SocketAddr;

use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpListener;

use crate::testkit::*;
use crate::*;

const NEW_BIN: &[u8] = b"new-binary-content";
const JOB: &str = "550e8400-e29b-41d4-a716-446655440000";

/// 按路径回应：/bin → 200 带内容；/redir → 302 到 /bin；/redir-http → 302 到 http 地址（https 时才有意义）；其余 404。
async fn serve(body: Vec<u8>) -> SocketAddr {
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = l.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((mut s, _)) = l.accept().await {
            let body = body.clone();
            tokio::spawn(async move {
                let mut buf = vec![0u8; 4096];
                let n = s.read(&mut buf).await.unwrap_or(0);
                let req = String::from_utf8_lossy(&buf[..n]).to_string();
                let path = req.split_whitespace().nth(1).unwrap_or("/").to_owned();
                let resp: Vec<u8> = match path.as_str() {
                    p if p.starts_with("/bin") => {
                        let mut r = format!(
                            "HTTP/1.1 200 OK\r\nContent-Length: {}\r\nConnection: close\r\n\r\n",
                            body.len()
                        )
                        .into_bytes();
                        r.extend_from_slice(&body);
                        r
                    }
                    "/redir" => b"HTTP/1.1 302 Found\r\nLocation: /bin?t=secret\r\nContent-Length: 0\r\nConnection: close\r\n\r\n".to_vec(),
                    _ => b"HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n".to_vec(),
                };
                let _ = s.write_all(&resp).await;
            });
        }
    });
    addr
}

fn agent(dir: &std::path::Path, key: &TestKey) -> Agent {
    Agent {
        dir: dir.to_owned(),
        keyring: key.keyring(),
        build_serial: 100,
        goarch: local_goarch().to_owned(),
        binary_sha256: String::new(),
        allow_http: true,
        max_bytes: 0,
        roots: None,
    }
}

fn req(key: &TestKey, url: String, binary: &[u8]) -> StageRequest {
    let m = manifest_for(200, binary);
    StageRequest {
        job_id: JOB.into(),
        signature: key.sign(&m),
        manifest: m,
        binary_url: url,
        confirm_within_sec: 120,
    }
}

#[tokio::test]
async fn stage_writes_all_files_request_last() {
    let d = tempfile::tempdir().unwrap();
    let key = TestKey::random();
    let addr = serve(NEW_BIN.to_vec()).await;
    let a = agent(d.path(), &key);
    let r = req(&key, format!("http://{addr}/redir"), NEW_BIN);
    a.stage(&r).await.unwrap();
    assert_eq!(std::fs::read(d.path().join(FILE_NEXT)).unwrap(), NEW_BIN);
    assert_eq!(
        std::fs::read(d.path().join(FILE_MANIFEST)).unwrap(),
        r.manifest
    );
    assert_eq!(
        std::fs::read(d.path().join(FILE_SIGNATURE)).unwrap(),
        r.signature
    );
    let rq: Request =
        serde_json::from_slice(&std::fs::read(d.path().join(FILE_REQUEST)).unwrap()).unwrap();
    assert_eq!((rq.job_id.as_str(), rq.confirm_within_sec), (JOB, 120));
    assert!(!d.path().join(FILE_NEXT_TMP).exists());
    // 再来一次：request 还在 = busy
    let e = a.stage(&r).await.unwrap_err();
    assert_eq!(e.code, REASON_BUSY);
}

/// 验收用例二（节点侧）：下载内容与清单摘要不符 → sha256_mismatch，不留半截文件。
#[tokio::test]
async fn stage_hash_mismatch_leaves_nothing() {
    let d = tempfile::tempdir().unwrap();
    let key = TestKey::random();
    let addr = serve(b"something-else".to_vec()).await;
    let a = agent(d.path(), &key);
    let e = a
        .stage(&req(&key, format!("http://{addr}/bin"), NEW_BIN))
        .await
        .unwrap_err();
    assert_eq!(e.code, REASON_SHA256_MISMATCH);
    assert_eq!(std::fs::read_dir(d.path()).unwrap().count(), 0);
}

/// 验收用例一（节点侧）：签名错不下载。
#[tokio::test]
async fn stage_bad_signature_no_download() {
    let d = tempfile::tempdir().unwrap();
    let key = TestKey::random();
    let a = agent(d.path(), &key);
    let mut r = req(&key, "http://127.0.0.1:1/bin".into(), NEW_BIN);
    r.signature = TestKey::random().sign(&r.manifest);
    assert_eq!(
        a.stage(&r).await.unwrap_err().code,
        REASON_SIGNATURE_INVALID
    );
}

#[tokio::test]
async fn stage_url_rules() {
    let d = tempfile::tempdir().unwrap();
    let key = TestKey::random();
    let mut a = agent(d.path(), &key);
    a.allow_http = false;
    for url in [
        "http://127.0.0.1/bin",
        "ftp://x/bin",
        "not a url",
        "https:///x",
    ] {
        let e = a.stage(&req(&key, url.into(), NEW_BIN)).await.unwrap_err();
        assert_eq!(e.code, REASON_DOWNLOAD_FAILED, "{url}");
        assert!(!e.detail.contains("secret"));
    }
    // HTTP 错误码、超上限
    a.allow_http = true;
    let addr = serve(NEW_BIN.to_vec()).await;
    let e = a
        .stage(&req(
            &key,
            format!("http://{addr}/missing?t=secret"),
            NEW_BIN,
        ))
        .await
        .unwrap_err();
    assert!(e.detail.contains("404"), "{e}");
    a.max_bytes = 4;
    let e = a
        .stage(&req(&key, format!("http://{addr}/bin?t=secret"), NEW_BIN))
        .await
        .unwrap_err();
    assert!(e.detail.contains("超过上限"), "{e}");
    assert!(!e.detail.contains("secret"));
    assert_eq!(std::fs::read_dir(d.path()).unwrap().count(), 0);
    // 任务 id 不合规
    let mut r = req(&key, format!("http://{addr}/bin"), NEW_BIN);
    r.job_id = "a/b".into();
    assert_eq!(a.stage(&r).await.unwrap_err().code, REASON_MANIFEST_INVALID);
}

#[test]
fn healthy_and_result_files() {
    let d = tempfile::tempdir().unwrap();
    let key = TestKey::random();
    let mut a = agent(d.path(), &key);
    a.binary_sha256 = sha256_hex(NEW_BIN);
    assert!(!a.mark_healthy().unwrap());
    let marker = Marker {
        job_id: JOB.into(),
        sha256: sha256_hex(NEW_BIN),
    };
    std::fs::write(
        d.path().join(FILE_APPLYING),
        serde_json::to_vec(&marker).unwrap(),
    )
    .unwrap();
    assert!(a.mark_healthy().unwrap());
    let h: Marker =
        serde_json::from_slice(&std::fs::read(d.path().join(FILE_HEALTHY)).unwrap()).unwrap();
    assert_eq!(h, marker);
    // 摘要不是自己：不写
    a.binary_sha256 = "x".into();
    std::fs::remove_file(d.path().join(FILE_HEALTHY)).unwrap();
    assert!(!a.mark_healthy().unwrap());

    assert!(a.result().unwrap().is_none());
    let r = UpgradeResult {
        job_id: JOB.into(),
        phase: PHASE_ROLLED_BACK.into(),
        reason_code: REASON_CONFIRM_TIMEOUT.into(),
        detail: "d".into(),
    };
    std::fs::write(d.path().join(FILE_RESULT), serde_json::to_vec(&r).unwrap()).unwrap();
    assert_eq!(a.result().unwrap().unwrap(), r);
    let mut other = r.clone();
    other.detail = "x".into();
    a.remove_result(&other).unwrap();
    assert!(d.path().join(FILE_RESULT).exists());
    a.remove_result(&r).unwrap();
    assert!(!d.path().join(FILE_RESULT).exists());
    std::fs::write(d.path().join(FILE_RESULT), br#"{"phase":"OK"}"#).unwrap();
    assert!(a.result().is_err());
}
