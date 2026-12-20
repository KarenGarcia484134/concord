use std::future::poll_fn;
use std::io;
use std::net::{IpAddr, Ipv4Addr, SocketAddr};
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

use super::Session;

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
    fn packet_stack(&self, addr: Ipv4Addr, mtu: usize) -> io::Result<&PacketStack> {
        let stack = self.stack.get_or_init(|| {
            let wired = Stack::start_within(
                &StackConfig {
                    addrs: vec![addr.into()],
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

pub(super) async fn connect(
    session: Arc<Session>,
    cx: &DialCx<'_>,
    dst: &Address,
    inner: Ipv4Addr,
    mtu: usize,
) -> io::Result<BoxStream> {
    let ip = candidates(cx, dst, IpVersion::Ipv4).await?.first();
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
    Ok(Box::new(IpStream::new(conn, session)))
}

struct PacketTunnel {
    session: Arc<Session>,
    resolver: Arc<dyn HostResolver>,
    initiator: Initiator,
}

impl SessionTunnel for PacketTunnel {
    fn resolve(&self, host: String) -> impl Future<Output = io::Result<IpAddr>> + Send + 'static {
        let resolver = self.resolver.clone();
        let initiator = self.initiator;
        async move {
            resolver
                .lookup(&host, IpVersion::Ipv4, initiator)
                .await?
                .first(IpVersion::Ipv4)
                .ok_or_else(|| CoreError::IpNotFound(host).into())
        }
    }

    fn usable(&self) -> bool {
        self.session.usable()
    }
}

pub(super) async fn associate(
    session: Arc<Session>,
    cx: &DialCx<'_>,
    dst: &Address,
    inner: Ipv4Addr,
    mtu: usize,
) -> io::Result<Arc<dyn PacketSession>> {
    let port = session.packet_stack(inner, mtu)?.stack.bind_udp()?;
    let tunnel = PacketTunnel {
        session,
        resolver: cx.env.session_resolver().clone(),
        initiator: cx.initiator,
    };
    let udp = StackSession::new(port, tunnel);
    if let Address::Domain(host, _) = dst {
        udp.seed(host).await?;
    }
    Ok(Arc::new(udp))
}
