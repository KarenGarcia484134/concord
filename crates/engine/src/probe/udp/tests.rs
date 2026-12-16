use std::collections::VecDeque;
use std::sync::Mutex;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::task::{Context, Poll};

use concord_common::sync::lock;
use concord_common::waiters::Ticket;

use super::*;
use crate::probe::testing::FakeEnv;

fn socket(ip: u8, port: u16) -> SocketAddr {
    SocketAddr::from(([192, 0, 2, ip], port))
}

fn plain_attr(data: &mut Vec<u8>, tag: u16, addr: SocketAddr) {
    data.extend(tag.to_be_bytes());
    data.extend(if addr.is_ipv4() {
        [0, 8, 0, 1]
    } else {
        [0, 20, 0, 2]
    });
    data.extend(addr.port().to_be_bytes());
    match addr.ip() {
        IpAddr::V4(ip) => data.extend(ip.octets()),
        IpAddr::V6(ip) => data.extend(ip.octets()),
    }
    let len = (data.len() - 20) as u16;
    data[2..4].copy_from_slice(&len.to_be_bytes());
}

#[test]
fn probe_udp_checks_transaction_length_padding_and_address_precedence() {
    let tx = [7; 12];
    let req = request(tx, 6);
    assert_eq!(&req[..8], &[0, 1, 0, 8, 0x21, 0x12, 0xa4, 0x42]);
    assert_eq!(&req[20..], &[0, 3, 0, 4, 0, 0, 0, 6]);
    let mut data = request(tx, 0);
    data[0] = 1;
    data.extend([0x80, 0x22, 0, 1, b'x', 0, 0, 0]);
    plain_attr(&mut data, 1, socket(1, 4000));
    plain_attr(&mut data, 4, socket(2, 3478));
    plain_attr(&mut data, 5, socket(3, 3479));
    let legacy = decode(&data, &req).unwrap();
    assert_eq!(legacy.mapped, Some(socket(1, 4000)));
    assert_eq!(legacy.origin, Some(socket(2, 3478)));
    assert_eq!(legacy.other, Some(socket(3, 3479)));
    data.extend([0, 32, 0, 8, 0, 1, 0xa1, 0x47, 0xe1, 0x12, 0xa6, 0x43]);
    plain_attr(&mut data, 0x802b, socket(4, 3478));
    plain_attr(&mut data, 0x802c, socket(5, 3479));
    plain_attr(&mut data, 1, socket(1, 4000));
    let modern = decode(&data, &req).unwrap();
    assert_eq!(modern.mapped, Some(socket(1, 32853)));
    assert_eq!(modern.origin, Some(socket(4, 3478)));
    assert_eq!(modern.other, Some(socket(5, 3479)));
    for n in 0..data.len() {
        assert!(decode(&data[..n], &req).is_none());
    }
    assert!(decode(&data, &request([8; 12], 6)).is_none());
    data[4] ^= 1;
    assert!(decode(&data, &req).is_none());
    data[4] ^= 1;
    data[22] = 0xff;
    assert!(decode(&data, &req).is_none());
}

#[test]
fn probe_udp_decodes_ipv6_rfc5769_vector_and_rejects_unsafe_redirects() {
    let req = request(
        [
            0xb7, 0xe7, 0xa7, 0x01, 0xbc, 0x34, 0xd6, 0x86, 0xfa, 0x87, 0xdf, 0xae,
        ],
        0,
    );
    let mut data = req.clone();
    data[0] = 1;
    data[3] = 24;
    data.extend([
        0, 32, 0, 20, 0, 2, 0xa1, 0x47, 0x01, 0x13, 0xa9, 0xfa, 0xa5, 0xd3, 0xf1, 0x79, 0xbc, 0x25,
        0xf4, 0xb5, 0xbe, 0xd2, 0xb9, 0xd9,
    ]);
    let mapped = decode(&data, &req).unwrap().mapped.unwrap();
    assert_eq!(
        mapped,
        "[2001:db8:1234:5678:11:2233:4455:6677]:32853"
            .parse()
            .unwrap()
    );
    for address in [
        "127.0.0.1:3479",
        "10.0.0.1:3479",
        "100.64.0.1:3479",
        "[2001:db8::1]:3479",
        "192.0.2.1:3479",
        "192.0.2.2:3478",
    ] {
        assert!(!usable(socket(1, 3478), address.parse().unwrap()));
    }
}

struct Wire {
    respond: fn(SocketAddr, u8) -> Option<(SocketAddr, u16)>,
    sent: Mutex<Vec<(SocketAddr, u8, Vec<u8>)>>,
    replies: Mutex<VecDeque<(Address, Vec<u8>)>>,
    closed: AtomicUsize,
}

impl Wire {
    fn new(respond: fn(SocketAddr, u8) -> Option<(SocketAddr, u16)>) -> Arc<Self> {
        Arc::new(Self {
            respond,
            sent: Mutex::default(),
            replies: Mutex::default(),
            closed: AtomicUsize::new(0),
        })
    }

    async fn run(
        self: &Arc<Self>,
        multi: bool,
        timeout: u64,
        servers: &[SocketAddr],
    ) -> UdpProbeResult {
        let env = FakeEnv::new(&["test"]);
        *lock(&env.packet) = Some((self.clone(), multi));
        let servers = servers.iter().map(ToString::to_string).collect::<Vec<_>>();
        env.prober().udp("test", &servers, Some(timeout)).await
    }
}

impl PacketSession for Wire {
    fn poll_send_with(
        &self,
        _: &mut Context<'_>,
        _: Option<&mut Ticket>,
        pkt: &mut PacketBuf,
        dst: &Address,
    ) -> Poll<io::Result<()>> {
        let Address::Socket(dst) = *dst else {
            panic!("test needs socket")
        };
        let req = pkt.as_slice();
        let flags = req.get(27).copied().unwrap_or(0);
        lock(&self.sent).push((dst, flags, req[8..20].to_vec()));
        if let Some((from, port)) = (self.respond)(dst, flags) {
            let mut answer = req[..20].to_vec();
            answer[0] = 1;
            let mapped = if from.is_ipv6() {
                SocketAddr::new("2001:db8::10".parse().unwrap(), port)
            } else {
                socket(42, port)
            };
            plain_attr(&mut answer, 1, mapped);
            plain_attr(&mut answer, 0x802b, from);
            plain_attr(&mut answer, 0x802c, socket(2, 3479));
            let mut replies = lock(&self.replies);
            replies.push_back((Address::Socket(from), vec![0; 20]));
            replies.push_back((Address::Socket(from), answer));
        }
        Poll::Ready(Ok(()))
    }

    fn poll_recv(&self, _: &mut Context<'_>, pkt: &mut PacketBuf) -> Poll<io::Result<Address>> {
        let Some((from, answer)) = lock(&self.replies).pop_front() else {
            return Poll::Pending;
        };
        pkt.extend_from_slice(&answer);
        Poll::Ready(Ok(from))
    }

    fn close(&self) {
        self.closed.fetch_add(1, Ordering::SeqCst);
    }
}

fn full_cone(dst: SocketAddr, flags: u8) -> Option<(SocketAddr, u16)> {
    Some((if flags == 6 { socket(2, 3479) } else { dst }, 4000))
}

#[tokio::test(start_paused = true)]
async fn probe_udp_classifies_cones_filtering_before_mapping() {
    let primary = socket(1, 3478);
    let full = Wire::new(full_cone);
    let result = full.run(true, 0, &[primary]).await;
    assert_eq!(result.status, "supported");
    assert_eq!(result.nat_type, "full-cone");
    assert_eq!(result.mapping, INDEPENDENT);
    assert_eq!(result.filtering, INDEPENDENT);
    assert_eq!(result.external_addr, "192.0.2.42:4000");
    assert_eq!(result.delay, 1);
    assert_eq!(full.closed.load(Ordering::SeqCst), 1);
    assert_eq!(
        lock(&full.sent)
            .iter()
            .map(|(a, f, _)| (*a, *f))
            .collect::<Vec<_>>(),
        [(primary, 0), (primary, 6), (socket(2, 3478), 0)]
    );

    let restricted = Wire::new(|dst, flags| match flags {
        6 => None,
        2 => Some((socket(1, 3479), 4000)),
        _ => Some((dst, 4000)),
    });
    let result = restricted.run(true, 8000, &[primary]).await;
    assert_eq!(
        (result.filtering, result.nat_type),
        (BY_ADDRESS, "restricted-cone")
    );
    let port = Wire::new(|dst, flags| (flags == 0).then_some((dst, 4000)));
    let result = port.run(true, 8000, &[primary]).await;
    assert_eq!(
        (result.filtering, result.nat_type),
        (BY_PORT, "port-restricted-cone")
    );
    let sent = lock(&port.sent);
    assert_eq!(sent[1], sent[2]);
    assert_eq!(sent[3], sent[4]);
    assert_ne!(sent[2].2, sent[3].2);
}

#[tokio::test(start_paused = true)]
async fn probe_udp_symmetric_mapping_compares_the_two_alternate_endpoints() {
    let primary = socket(1, 3478);
    let by_ip = Wire::new(|dst, _| {
        Some((
            dst,
            if dst.ip() == socket(2, 0).ip() {
                5000
            } else {
                4000
            },
        ))
    });
    let result = by_ip.run(true, 8000, &[primary]).await;
    assert_eq!((result.nat_type, result.mapping), ("symmetric", BY_ADDRESS));
    let by_port = Wire::new(|dst, _| {
        Some((
            dst,
            if dst == socket(1, 3478) {
                4000
            } else {
                dst.port()
            },
        ))
    });
    let result = by_port.run(true, 8000, &[primary]).await;
    assert_eq!((result.nat_type, result.mapping), ("symmetric", BY_PORT));
    let dropped = Wire::new(|dst, _| {
        (dst.port() == 3478).then_some((dst, if dst == socket(1, 3478) { 4000 } else { 4001 }))
    });
    let result = dropped.run(true, 8000, &[primary]).await;
    assert_eq!((result.nat_type, result.mapping), ("symmetric", UNKNOWN));
}

#[tokio::test(start_paused = true)]
async fn probe_udp_keeps_partial_results_when_evidence_is_inconclusive() {
    let primary = socket(1, 3478);
    let ignored = Wire::new(|dst, _| Some((dst, 4000)));
    let result = ignored.run(true, 8000, &[primary]).await;
    assert_eq!(
        (result.nat_type, result.filtering, result.mapping),
        (UNKNOWN, UNKNOWN, INDEPENDENT)
    );
    let locked = Wire::new(|_, _| Some((socket(1, 3478), 4000)));
    let result = locked.run(true, 8000, &[primary]).await;
    assert_eq!((result.nat_type, result.mapping), (UNKNOWN, UNKNOWN));
    let one = Wire::new(full_cone);
    let result = one.run(false, 8000, &[primary]).await;
    assert_eq!((result.status, result.nat_type), ("supported", UNKNOWN));
    assert_eq!(lock(&one.sent).len(), 1);
    let clipped = Wire::new(|dst, flags| (flags == 0).then_some((dst, 4000)));
    let result = clipped.run(true, 1300, &[primary]).await;
    assert_eq!(
        (result.status, result.nat_type, result.filtering),
        ("supported", UNKNOWN, UNKNOWN)
    );
    assert_eq!(clipped.closed.load(Ordering::SeqCst), 1);
}

#[tokio::test(start_paused = true)]
async fn probe_udp_fallback_missing_disabled_and_timeout() {
    let env = FakeEnv::new(&["test"]);
    let prober = env.prober();
    assert_eq!(prober.udp("missing", &[], None).await.status, "failed");
    assert_eq!(prober.udp("test", &[], None).await.status, "disabled");
    let permits = prober
        .slots
        .acquire_many(prober.slots.available_permits() as u32)
        .await
        .unwrap();
    assert_eq!(
        prober.udp("test", &["bad:0".into()], None).await.status,
        "disabled"
    );
    *lock(&env.packet) = Some((Wire::new(full_cone), true));
    assert_eq!(prober.udp("test", &[], Some(10)).await.status, "timeout");
    assert!(lock(&env.dials).is_empty());
    drop(permits);
    assert_eq!(
        prober.udp("test", &["bad:0".into()], None).await.status,
        "failed"
    );
    let wire = Wire::new(|_, _| None);
    let start = Instant::now();
    assert_eq!(
        wire.run(true, 100, &[socket(1, 3478)]).await.status,
        "timeout"
    );
    assert_eq!(start.elapsed(), Duration::from_millis(100));
    assert_eq!(wire.closed.load(Ordering::SeqCst), 1);
    let fallback = Wire::new(|dst, flags| {
        if dst == socket(9, 3478) {
            None
        } else {
            full_cone(dst, flags)
        }
    });
    let result = fallback
        .run(true, 8000, &[socket(9, 3478), socket(1, 3478)])
        .await;
    assert_eq!(
        (result.nat_type, result.server.as_str()),
        ("full-cone", "192.0.2.1:3478")
    );
    assert_eq!(fallback.closed.load(Ordering::SeqCst), 2);
}

#[tokio::test(start_paused = true)]
async fn probe_udp_uses_each_family_once_and_honors_the_adapter_peer() {
    let env = FakeEnv::new(&["test"]);
    let wire = Wire::new(|dst, _| dst.is_ipv6().then_some((dst, 4000)));
    *lock(&env.packet) = Some((wire, true));
    *lock(&env.packet_ips) = concord_common::LookupIps {
        v4: vec![socket(9, 0).ip(), socket(8, 0).ip()],
        v6: vec![
            "2001:db8::1".parse().unwrap(),
            "2001:db8::2".parse().unwrap(),
        ],
    };
    let result = env
        .prober()
        .udp("test", &["dual.test:3478".into()], Some(3000))
        .await;
    assert_eq!(result.external_addr, "[2001:db8::10]:4000");
    assert_eq!(result.status, "supported");
    assert_eq!(
        lock(&env.dials)
            .iter()
            .map(|(a, _)| a.to_owned())
            .collect::<Vec<_>>(),
        ["192.0.2.9:3478", "[2001:db8::1]:3478"]
    );

    *lock(&env.packet_ips) = Default::default();
    let wire = Wire::new(full_cone);
    *lock(&env.packet) = Some((wire.clone(), true));
    for requested in ["remote-only.invalid:3478", "127.0.0.1:3478"] {
        lock(&env.hosts).insert(requested.into(), socket(1, 3478));
        let result = env
            .prober()
            .udp("test", &[requested.into()], Some(3000))
            .await;
        assert_eq!(
            (result.status, result.nat_type, result.server.as_str()),
            ("supported", "full-cone", requested)
        );
        assert_eq!(lock(&wire.sent).first().unwrap().0, socket(1, 3478));
    }
}

#[tokio::test(start_paused = true)]
async fn probe_udp_complete_mapping_beats_binding_only_even_if_filter_is_unknown() {
    let wire = Wire::new(|dst, _| Some((dst, 4000)));
    let result = wire
        .run(true, 8000, &[socket(2, 3478), socket(1, 3478)])
        .await;
    assert_eq!(result.server, "192.0.2.1:3478");
    assert_eq!(
        (result.nat_type, result.mapping, result.filtering),
        (UNKNOWN, INDEPENDENT, UNKNOWN)
    );
}
