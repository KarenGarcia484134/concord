use std::future::poll_fn;
use std::io;
use std::net::{IpAddr, SocketAddr};
use std::sync::{Arc, OnceLock};

use concord_common::{
    Address, BoxStream, CoreError, DialCx, HostResolver, Initiator, IpVersion, PacketSession,
    RawSocket, SockOpts, SocketFactory, candidates,
};
use concord_tsnet::Event;
use concord_tsnet::tsubasa::TsubasaHost;
use gotatun::packet::Packet;

use crate::stack::{
    Congestion, IpStream, SessionTunnel, Stack, StackConfig, StackDriver, StackSend, StackSession,
};

use super::{Lease, Session};

pub(super) struct Host {
    pub(super) sockets: Arc<dyn SocketFactory>,
    pub(super) opts: SockOpts,
    pub(super) stack: OnceLock<StackSend>,
}

impl TsubasaHost for Host {
    fn prepare_socket(&self, fd: RawSocket, ipv6: bool, _: bool, addr: &str) -> bool {
        let dest = addr.parse::<SocketAddr>().ok().map(|a| a.ip());
        self.sockets
            .prepare_foreign(fd, ipv6, dest, &self.opts)
            .is_ok()
    }

    fn event(&self, event: Event<'_>) {
        match event {
            Event::Error(msg) => tracing::warn!(target: "tsubasa", "{msg}"),
            Event::Log(msg) => tracing::info!(target: "tsubasa", "{msg}"),
            Event::Debug(msg) => tracing::debug!(target: "tsubasa", "{msg}"),
            _ => {}
        }
    }

    fn verbose(&self) -> bool {
        tracing::enabled!(target: "tsubasa", tracing::Level::DEBUG)
    }

    fn packet(&self, packet: &[u8]) {
        if let Some(stack) = self.stack.get() {
            stack.offer(Packet::from_bytes(bytes::BytesMut::from(packet)));
        }
    }
}

pub(super) struct PacketStack {
    stack: Arc<Stack>,
    pub(super) driver: StackDriver,
}

impl Session {
    fn packet_stack(&self, addrs: &[IpAddr], mtu: usize) -> io::Result<&PacketStack> {
        let stack = self.stack.get_or_init(|| {
            let wired = Stack::start_within(
                &StackConfig {
                    addrs: addrs.to_vec(),
                    mtu,
                    gso: false,
                },
                None,
                &self.tasks,
            );
            let _ = self.host.stack.set(wired.send);
            let mut recv = wired.recv;
            let client = self.client.clone();
            self.tasks.spawn_detached(async move {
                let mut batch = Vec::new();
                while recv
                    .recv_many(&mut batch, concord_tsnet::BATCH)
                    .await
                    .is_ok()
                {
                    for packet in batch.drain(..) {
                        if let Err(err) = client.send_packet(&packet)
                            && err.kind() != io::ErrorKind::WouldBlock
                        {
                            return;
                        }
                    }
                }
            });
            PacketStack {
                stack: wired.stack,
                driver: wired.driver,
            }
        });
        if !self.usable() || stack.driver.is_finished() {
            stack.driver.stop();
            return Err(io::ErrorKind::BrokenPipe.into());
        }
        Ok(stack)
    }
}

fn version(addrs: &[IpAddr]) -> IpVersion {
    match addrs {
        [IpAddr::V4(_)] => IpVersion::Ipv4,
        [IpAddr::V6(_)] => IpVersion::Ipv6,
        _ => IpVersion::Dual,
    }
}

pub(super) async fn connect(
    session: Lease,
    cx: &DialCx<'_>,
    dst: &Address,
    inner: &[IpAddr],
    mtu: usize,
) -> io::Result<BoxStream> {
    let ip = candidates(cx, dst, version(inner)).await?.first();
    let stack = &session.packet_stack(inner, mtu)?.stack;
    let mut conn = stack.connect_tcp(SocketAddr::new(ip, dst.port()), Congestion::default())?;
    let established = poll_fn(|cx| conn.poll_established(cx));
    if let Some(wait) = cx.remaining() {
        tokio::time::timeout(wait, established)
            .await
            .map_err(|_| io::ErrorKind::TimedOut)??;
    } else {
        established.await?;
    }
    Ok(Box::new(IpStream::new(conn, Arc::new(session))))
}

struct PacketTunnel {
    session: Lease,
    resolver: Arc<dyn HostResolver>,
    initiator: Initiator,
    version: IpVersion,
}

impl SessionTunnel for PacketTunnel {
    fn resolve(&self, host: String) -> impl Future<Output = io::Result<IpAddr>> + Send + 'static {
        let resolver = self.resolver.clone();
        let initiator = self.initiator;
        let version = self.version;
        async move {
            resolver
                .lookup(&host, version, initiator)
                .await?
                .first(version)
                .ok_or_else(|| CoreError::IpNotFound(host).into())
        }
    }

    fn usable(&self) -> bool {
        self.session.usable()
    }
}

pub(super) async fn associate(
    session: Lease,
    cx: &DialCx<'_>,
    dst: &Address,
    inner: &[IpAddr],
    mtu: usize,
) -> io::Result<Arc<dyn PacketSession>> {
    let port = session.packet_stack(inner, mtu)?.stack.bind_udp()?;
    let tunnel = PacketTunnel {
        session,
        resolver: cx.env.session_resolver().clone(),
        initiator: cx.initiator,
        version: version(inner),
    };
    let udp = StackSession::new(port, tunnel);
    if let Address::Domain(host, _) = dst {
        udp.seed(host).await?;
    }
    Ok(Arc::new(udp))
}
