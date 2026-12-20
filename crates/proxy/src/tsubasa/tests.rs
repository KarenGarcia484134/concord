#![allow(clippy::unwrap_used, reason = "loopback integration assertions")]

use std::future::poll_fn;
use std::time::Duration;

use concord_common::{Address, DialCx, Initiator, Outbound, PacketBuf, PacketSessionExt};
use concord_config::{Capabilities, ProxyParse, parse_proxy, proxy::ProxyKind};
use concord_tls::TrustStore;
use concord_tsnet::{Library, TsubasaFixture};
use serde_json::json;
use tokio::io::{AsyncReadExt, AsyncWriteExt};

use super::build_with;
use crate::BuildCtx;
use crate::testing::{test_env, test_tasks};

fn config(server: std::net::SocketAddr, quic: bool) -> concord_config::Map {
    let raw = json!({
        "type": "tsubasa", "name": "loopback", "server": server.ip().to_string(), "port": server.port(),
        "password": "concord loopback test", "obfs": !quic, "obfs-prefix": "tls",
        "look": if quic { "quic" } else { "" }, "sni": "example.com",
        "calibrate": false
    });
    raw.as_object().unwrap().clone()
}

#[tokio::test]
async fn tsubasa_ffi_loopback() {
    let lib = Library::build_and_load_ctstest().unwrap();
    for quic in [false, true] {
        let fixture = TsubasaFixture::start(lib, quic).unwrap();
        let (tcp_target, udp_target) = fixture.targets.unwrap();
        let ProxyParse::Ok(def) =
            parse_proxy(&config(fixture.server, quic), &Capabilities::full()).unwrap()
        else {
            panic!("invalid fixture config");
        };
        let ProxyKind::Tsubasa(opts) = &def.kind else {
            panic!("wrong proxy type");
        };
        let ctx = BuildCtx::new(TrustStore::new(b"", Vec::new()), test_tasks());
        let node = build_with(&def, opts, &ctx, Library::build_and_load_ctstest).unwrap();
        let env = test_env();
        let dial = DialCx::new(&env, Initiator::Other, None);
        let limit = Duration::from_secs(20);

        tokio::time::timeout(limit, async {
            let tcp_dst = Address::Socket(tcp_target);
            let tcp = node.connect(&dial, &tcp_dst).await.unwrap();
            let (mut read, mut write) = tokio::io::split(tcp);
            let data = vec![b'x'; 96 * 1024];
            let tx = async {
                write.write_all(&data).await.unwrap();
                write.flush().await.unwrap();
                write.shutdown().await.unwrap();
            };
            let rx = async {
                let mut echoed = Vec::new();
                read.read_to_end(&mut echoed).await.unwrap();
                assert_eq!(echoed, data);
            };
            tokio::join!(tx, rx);

            let udp_dst = Address::Socket(udp_target);
            let udp = node.associate(&dial, &udp_dst).await.unwrap();
            let mut send = PacketBuf::from_slice(b"concord UDP");
            let mut recv = PacketBuf::take();
            udp.send(&mut send, &udp_dst).await.unwrap();
            let from = poll_fn(|cx| udp.poll_recv(cx, &mut recv)).await.unwrap();
            assert_eq!(from, udp_dst);
            assert_eq!(recv.as_slice(), b"concord UDP");
            node.link_changed();
            assert!(poll_fn(|cx| udp.poll_recv(cx, &mut recv)).await.is_err());
        })
        .await
        .unwrap();
    }
}

#[tokio::test]
async fn tsubasa_tcp_carrier_uses_packet_stack() {
    use std::net::{Ipv4Addr, SocketAddr};

    use concord_common::SockOpts;
    use concord_netstack::wire::{L4Checksum, Parsed, build_udp, parse_packet, parse_udp};

    let lib = Library::build_and_load_ctstest().unwrap();
    let env = test_env();
    let echo = env
        .sockets
        .bind_udp(Ipv4Addr::LOCALHOST.into(), &SockOpts::default())
        .unwrap();
    let fixture =
        TsubasaFixture::start_packet_server(lib, echo.local_addr().unwrap().port()).unwrap();
    let mut raw = config(fixture.server, false);
    raw.insert("transport".into(), json!("tcp"));
    raw.insert("sni".into(), json!(""));
    raw.insert("obfs".into(), json!(false));
    let ProxyParse::Ok(def) = parse_proxy(&raw, &Capabilities::full()).unwrap() else {
        panic!("invalid fixture config");
    };
    let ProxyKind::Tsubasa(opts) = &def.kind else {
        panic!("wrong proxy type")
    };
    let ctx = BuildCtx::new(TrustStore::new(b"", Vec::new()), test_tasks());
    let node = build_with(&def, opts, &ctx, Library::build_and_load_ctstest).unwrap();
    let dial = DialCx::new(&env, Initiator::Other, None);
    let dst = Address::new("192.0.2.2", 53);

    tokio::time::timeout(Duration::from_secs(20), async {
        let server = async {
            let mut request = [0; 1500];
            let (n, from) = echo.recv_from(&mut request).await.unwrap();
            let Parsed::Packet(ip) = parse_packet(request.get(..n).unwrap()).unwrap() else {
                panic!("unexpected fragment");
            };
            let udp = parse_udp(&ip).unwrap();
            let mut reply = [0; 1500];
            let n = build_udp(
                &mut reply,
                SocketAddr::new(ip.dst, udp.dst_port),
                SocketAddr::new(ip.src, udp.src_port),
                udp.payload,
                L4Checksum::Full,
            )
            .unwrap();
            echo.send_to(reply.get(..n).unwrap(), from).await.unwrap();
        };
        let client = async {
            let udp = node.associate(&dial, &dst).await.unwrap();
            let mut send = PacketBuf::from_slice(b"packet fallback");
            let mut recv = PacketBuf::take();
            udp.send(&mut send, &dst).await.unwrap();
            let from = poll_fn(|cx| udp.poll_recv(cx, &mut recv)).await.unwrap();
            assert_eq!(from, dst);
            assert_eq!(recv.as_slice(), b"packet fallback");
            node.reset_sessions();
        };
        tokio::join!(client, server);
    })
    .await
    .unwrap();
}

#[tokio::test]
async fn tsubasa_rejects_dialer_proxy_before_starting_go() {
    let mut raw = config("127.0.0.1:9".parse().unwrap(), false);
    raw.insert("dialer-proxy".into(), json!("another proxy"));
    let ProxyParse::Ok(def) = parse_proxy(&raw, &Capabilities::full()).unwrap() else {
        panic!("invalid fixture config");
    };
    let ProxyKind::Tsubasa(opts) = &def.kind else {
        panic!("wrong proxy type");
    };
    let ctx = BuildCtx::new(TrustStore::new(b"", Vec::new()), test_tasks());
    let node = build_with(&def, opts, &ctx, || panic!("Go should not be loaded")).unwrap();
    let env = test_env();
    let dial = DialCx::new(&env, Initiator::Other, None);
    let Err(error) = node.connect(&dial, &Address::new("example.com", 443)).await else {
        panic!("dialer-proxy was accepted");
    };
    assert_eq!(error.kind(), std::io::ErrorKind::Unsupported);
}
