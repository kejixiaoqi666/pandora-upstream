//! 通道请求头（同 Go `frawwire.ReadRequest` + `streamframe.UDPAssociationDestination`）。

use super::*;

fn req(cmd: u8, addr: &[u8]) -> Vec<u8> {
    let mut b = vec![1, cmd];
    b.extend_from_slice(addr);
    b
}

const V4: [u8; 7] = [1, 127, 0, 0, 1, 0x1f, 0x90];
const ANY4: [u8; 7] = [1, 0, 0, 0, 0, 0, 0];
const ANY6: [u8; 19] = [4, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0];

#[test]
fn request_header() {
    // 正常 TCP；多出的字节不算头
    let mut b = req(CMD_TCP, &V4);
    b.extend_from_slice(b"rest");
    let (cmd, t, n) = parse_request(&b).unwrap().unwrap();
    assert_eq!((cmd, n), (CMD_TCP, 9));
    assert_eq!(t, Target::Ip("127.0.0.1:8080".parse().unwrap()));
    // 域名
    let mut d = vec![3, 4];
    d.extend_from_slice(b"a.co");
    d.extend_from_slice(&[0, 80]);
    let (_, t, _) = parse_request(&req(CMD_TCP, &d)).unwrap().unwrap();
    assert_eq!(t, Target::Domain("a.co".into(), 80));
    // 不够长：再读
    assert!(parse_request(&req(CMD_TCP, &V4[..4])).unwrap().is_none());
    assert!(parse_request(&[1]).unwrap().is_none());
    // 版本、命令、地址类型不对
    assert!(parse_request(&[2, 1, 1]).is_err());
    assert!(parse_request(&[1, 3, 1]).is_err());
    assert!(parse_request(&[1, 1, 2]).is_err());
    // TCP 端口 0 拒；UDP 未指定 + 0 规范成 0.0.0.0:0，[::]:0 同
    assert!(parse_request(&req(CMD_TCP, &ANY4)).is_err());
    for a in [&ANY4[..], &ANY6[..], &[3, 0, 0, 0][..]] {
        let (cmd, t, _) = parse_request(&req(CMD_UDP, a)).unwrap().unwrap();
        assert_eq!(cmd, CMD_UDP);
        assert_eq!(t.port(), 0);
    }
    // UDP：端口非 0 的未指定地址、地址有效端口 0、空域名带端口都拒
    assert!(parse_request(&req(CMD_UDP, &[1, 0, 0, 0, 0, 0, 53])).is_err());
    assert!(parse_request(&req(CMD_UDP, &[1, 1, 1, 1, 1, 0, 0])).is_err());
    assert!(parse_request(&req(CMD_UDP, &[3, 0, 0, 53])).is_err());
    assert!(parse_request(&req(CMD_TCP, &[3, 0, 0, 0])).is_err());
    assert!(parse_request(&req(CMD_UDP, &V4)).unwrap().is_some());
}
