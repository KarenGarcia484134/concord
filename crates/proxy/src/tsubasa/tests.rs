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
        "look": if quic { "quic" } else { "" }, "hello": if quic { "browser" } else { "" }, "sni": "example.com",
        "calibrate": false
    });
    raw.as_object().unwrap().clone()
}

#[tokio::test]
async fn tsubasa_ffi_loopback() {
    let lib = Library::build_and_load_ctstest().unwrap();
    for (quic, legacy) in [(false, false), (true, false), (false, true)] {
        let fixture = if legacy {
            TsubasaFixture::start_legacy(lib).unwrap()
        } else {
            TsubasaFixture::start(lib, quic).unwrap()
        };
        let [tcp_target, udp_target, udp_alt] = fixture.targets.unwrap();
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
            let data = vec![b'x'; 512 * 1024];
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
            assert!(node.multi_destination_udp());
            let (session, _) = node.slot.get(super::Session::usable);
            assert_eq!(session.unwrap().client.capabilities().udp_ex, !legacy);
            let udp = node.associate(&dial, &udp_dst).await.unwrap();
            let mut recv = PacketBuf::take();
            let sizes = if legacy { [64, 128] } else { [1450, 3500] };
            for (target, size) in [udp_target, udp_alt].into_iter().zip(sizes) {
                let data = vec![size as u8; size];
                let mut send = PacketBuf::from_slice(&data);
                udp.send(&mut send, &Address::Socket(target)).await.unwrap();
                let from = poll_fn(|cx| udp.poll_recv(cx, &mut recv)).await.unwrap();
                assert_eq!(from.port(), target.port());
                if from.ip().is_some_and(|ip| !ip.is_unspecified()) {
                    assert_eq!(from, Address::Socket(target));
                }
                assert_eq!(recv.as_slice(), data);
            }
            let oversized_len = if legacy { 65530 } else { 4097 };
            let mut oversized = PacketBuf::from_slice(&vec![0; oversized_len]);
            let err = udp.send(&mut oversized, &udp_dst).await.unwrap_err();
            assert_eq!(err.kind(), std::io::ErrorKind::InvalidInput);
            assert_eq!(err.to_string(), "tsubasa datagram too large");
            node.link_changed();
            assert!(poll_fn(|cx| udp.poll_recv(cx, &mut recv)).await.is_err());
        })
        .await
        .unwrap();
    }
}

#[tokio::test]
async fn tsubasa_packet_carrier_uses_packet_stack() {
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
    raw.insert("sni".into(), json!(""));
    raw.insert("obfs".into(), json!(false));
    raw.insert("tun-addr".into(), json!("10.9.0.2/24,fd09::2/64"));
    let ProxyParse::Ok(def) = parse_proxy(&raw, &Capabilities::full()).unwrap() else {
        panic!("invalid fixture config");
    };
    let ProxyKind::Tsubasa(opts) = &def.kind else {
        panic!("wrong proxy type")
    };
    let ctx = BuildCtx::new(TrustStore::new(b"", Vec::new()), test_tasks());
    let node = build_with(&def, opts, &ctx, Library::build_and_load_ctstest).unwrap();
    let dial = DialCx::new(&env, Initiator::Other, None);
    tokio::time::timeout(Duration::from_secs(20), async {
        let server = async {
            for source in ["10.9.0.2", "fd09::2"] {
                let mut request = [0; 1500];
                let (n, from) = echo.recv_from(&mut request).await.unwrap();
                let Parsed::Packet(ip) = parse_packet(request.get(..n).unwrap()).unwrap() else {
                    panic!("unexpected fragment");
                };
                assert_eq!(ip.src.to_string(), source);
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
            }
        };
        let client = async {
            let udp = node
                .associate(&dial, &Address::new("192.0.2.2", 53))
                .await
                .unwrap();
            for host in ["192.0.2.2", "2001:db8::2"] {
                let dst = Address::new(host, 53);
                let mut send = PacketBuf::from_slice(b"packet fallback");
                let mut recv = PacketBuf::take();
                udp.send(&mut send, &dst).await.unwrap();
                let from = poll_fn(|cx| udp.poll_recv(cx, &mut recv)).await.unwrap();
                assert_eq!(from, dst);
                assert_eq!(recv.as_slice(), b"packet fallback");
            }
            node.reset_sessions();
        };
        tokio::join!(client, server);
    })
    .await
    .unwrap();
}

#[tokio::test]
async fn tsubasa_expands_ports_in_order() {
    let addr = Address::new("192.0.2.1", 443);
    let mut raw = config(addr.to_string().parse().unwrap(), false);
    raw.insert("ports".into(), json!("443,8443-8445/8443"));
    let ProxyParse::Ok(def) = parse_proxy(&raw, &Capabilities::full()).unwrap() else {
        panic!("invalid fixture")
    };
    let ProxyKind::Tsubasa(opts) = &def.kind else {
        panic!("wrong proxy type")
    };
    let ctx = BuildCtx::new(TrustStore::new(b"", Vec::new()), test_tasks());
    let node = build_with(&def, opts, &ctx, || panic!("Go should not be loaded")).unwrap();
    let env = test_env();
    let dial = DialCx::new(&env, Initiator::Other, None);
    assert_eq!(
        node.resolve_server(&dial, &addr).await.unwrap(),
        [
            "192.0.2.1:443",
            "192.0.2.1:8443",
            "192.0.2.1:8444",
            "192.0.2.1:8445",
        ]
    );
}

#[tokio::test]
async fn tsubasa_idle_session_stops_after_the_last_lease_and_redials() {
    use super::{Session, idle::IDLE_TIMEOUT};
    use std::sync::Arc;

    let lib = Library::build_and_load_ctstest().unwrap();
    let fixture = TsubasaFixture::start(lib, false).unwrap();
    let ProxyParse::Ok(def) =
        parse_proxy(&config(fixture.server, false), &Capabilities::full()).unwrap()
    else {
        panic!("invalid fixture")
    };
    let ProxyKind::Tsubasa(opts) = &def.kind else {
        panic!("wrong proxy type")
    };
    let ctx = BuildCtx::new(TrustStore::new(b"", Vec::new()), test_tasks());
    let node = build_with(&def, opts, &ctx, Library::build_and_load_ctstest).unwrap();
    let env = test_env();
    let dial = DialCx::new(&env, Initiator::Other, None);
    let active = node.session(&dial).await.unwrap();
    let first = node.slot.get(Session::usable).0.unwrap();
    tokio::time::pause();
    tokio::time::sleep(IDLE_TIMEOUT + Duration::from_secs(1)).await;
    assert!(first.client.alive());
    drop(active);
    tokio::time::sleep(IDLE_TIMEOUT + Duration::from_secs(1)).await;
    assert!(node.slot.get(|_| true).0.is_none());
    tokio::time::resume();
    tokio::time::timeout(Duration::from_secs(2), async {
        while first.client.alive() {
            tokio::time::sleep(Duration::from_millis(1)).await;
        }
    })
    .await
    .unwrap();
    let fresh = node.session(&dial).await.unwrap();
    let second = node.slot.get(Session::usable).0.unwrap();
    assert!(fresh.client.alive());
    assert!(!Arc::ptr_eq(&first, &second));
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
