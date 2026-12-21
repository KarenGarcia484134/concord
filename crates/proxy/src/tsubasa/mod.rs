mod idle;
mod packet;
mod stream;
mod udp;

#[cfg(test)]
mod tests;

use std::collections::HashSet;
use std::io;
use std::net::{IpAddr, Ipv4Addr, SocketAddr};
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, OnceLock};

use async_trait::async_trait;
use concord_common::{
    Address, BoxStream, DialCx, Outbound, OutboundInfo, OutboundKind, PacketSession, Tasks,
    candidates,
};
use concord_config::proxy::{ProxyDef, TsubasaOpts};
use concord_tsnet::Library;
use concord_tsnet::tsubasa::TsubasaClient;
use serde_json::json;

use crate::ctx::{BuildCtx, BuildError};
use crate::node::Egress;
use crate::session_slot::SessionSlot;

use self::idle::{Activity, Lease};
use self::packet::{Host, PacketStack};

type LoadLibrary = fn() -> Result<&'static Library, &'static concord_tsnet::LoadError>;

struct Tsubasa {
    info: OutboundInfo,
    egress: Egress,
    opts: TsubasaOpts,
    inner: Vec<IpAddr>,
    ports: Vec<u16>,
    port_cursor: Arc<AtomicUsize>,
    tasks: Tasks,
    slot: Arc<SessionSlot<Session>>,
    library: LoadLibrary,
}

struct Session {
    client: Arc<TsubasaClient>,
    host: Arc<Host>,
    stack: OnceLock<PacketStack>,
    stopping: AtomicBool,
    activity: Arc<Activity>,
    tasks: Tasks,
}

impl Session {
    fn usable(&self) -> bool {
        !self.stopping.load(Ordering::Acquire) && self.client.alive()
    }

    fn stop(&self) {
        if self.stopping.swap(true, Ordering::AcqRel) {
            return;
        }
        self.activity.stopped();
        if let Some(stack) = self.stack.get() {
            stack.driver.stop();
        }
        let client = self.client.clone();
        drop(self.tasks.spawn_blocking(move || client.stop()));
    }
}

impl Drop for Session {
    fn drop(&mut self) {
        self.stop();
    }
}

impl Tsubasa {
    async fn resolve_server(&self, cx: &DialCx<'_>, addr: &Address) -> io::Result<Vec<String>> {
        let found = candidates(cx, addr, self.egress.version()).await?;
        let first = found.first();
        let ips = found.into_ips();
        let mut addrs = Vec::new();
        let ips = std::iter::once(first)
            .chain(ips.v4.into_iter().chain(ips.v6).filter(|ip| *ip != first));
        let start = self.port_cursor.load(Ordering::Relaxed) % self.ports.len();
        for &port in self
            .ports
            .iter()
            .skip(start)
            .chain(self.ports.iter().take(start))
        {
            for ip in ips.clone() {
                let remote = SocketAddr::new(ip, port);
                if self.egress.is_carried(cx, remote) {
                    return Err(io::Error::new(
                        io::ErrorKind::Unsupported,
                        "tsubasa cannot open its carrier through a joined network",
                    ));
                }
                addrs.push(remote.to_string());
            }
        }
        Ok(addrs)
    }

    async fn start(&self, cx: &DialCx<'_>) -> io::Result<Arc<Session>> {
        let server = Address::new(&self.opts.server, self.opts.port);
        let servers = self.resolve_server(cx, &server).await?;
        let config = self.config(servers, cx);
        let host = Arc::new(Host {
            sockets: cx.env.sockets.clone(),
            opts: self.egress.sock_opts(cx.env),
            stack: OnceLock::new(),
        });
        let library = self.library;
        let tasks = self.tasks.clone();
        let port_cursor = (self.ports.len() > 1).then(|| self.port_cursor.clone());
        let session = self
            .tasks
            .spawn_blocking(move || -> io::Result<Arc<Session>> {
                let lib = library().map_err(|err| io::Error::other(err.to_string()))?;
                let client = match TsubasaClient::start(lib, &config, host.clone()) {
                    Ok(client) => client,
                    Err(err) => {
                        if let Some(cursor) = &port_cursor {
                            cursor.fetch_add(1, Ordering::Relaxed);
                        }
                        return Err(io::Error::other(err));
                    }
                };
                Ok(Arc::new(Session {
                    client: Arc::new(client),
                    host,
                    stack: OnceLock::new(),
                    stopping: AtomicBool::new(false),
                    activity: Activity::new(),
                    tasks,
                }))
            })
            .await
            .map_err(io::Error::other)??;
        self.tasks.spawn_detached(idle::evict_idle(
            Arc::downgrade(&session),
            Arc::downgrade(&self.slot),
            session.activity.clone(),
        ));
        Ok(session)
    }

    fn packet_mtu(&self) -> usize {
        let wire = if self.opts.mtu == 0 {
            1452
        } else {
            usize::from(self.opts.mtu)
        };
        let overhead = if self.opts.via.is_empty() { 72 } else { 109 };
        wire.saturating_sub(overhead).clamp(576, 1380)
    }

    fn config(&self, servers: Vec<String>, cx: &DialCx<'_>) -> String {
        let o = &self.opts;
        let timeout = cx
            .remaining()
            .map_or(0, |d| d.as_millis().clamp(1, i64::MAX as u128) as i64);
        json!({
            "servers": servers, "password": o.password, "via": o.via,
            "transport": o.transport, "obfs": o.obfs, "obfs_prefix": o.obfs_prefix,
            "look": o.look, "sni": o.sni, "skip_cert_verify": o.skip_cert_verify,
            "fec": o.fec, "fec_gen": o.fec_gen, "fec_min": o.fec_min,
            "fec_target": o.fec_target.parse::<f64>().unwrap_or_default(), "harq": o.harq,
            "paths": o.paths, "mtu": o.mtu, "window": o.window, "policy": o.policy,
            "calibrate": o.calibrate, "pmtu": o.pmtu, "reorder": o.reorder,
            "cc": o.cc, "cc_compete": o.cc_compete, "max_rate": o.max_rate,
            "hop": o.hop, "keepalive": o.keepalive, "start_timeout_ms": timeout,
        })
        .to_string()
    }

    async fn session(&self, cx: &DialCx<'_>) -> io::Result<Lease> {
        if self.egress.is_via() {
            return Err(io::Error::new(
                io::ErrorKind::Unsupported,
                "tsubasa does not support dialer-proxy",
            ));
        }
        loop {
            let session = self
                .slot
                .offer(
                    cx,
                    Session::usable,
                    async |cx| self.start(cx).await,
                    |s| s.stop(),
                )
                .await?;
            if let Some(lease) = Lease::acquire(session) {
                return Ok(lease);
            }
        }
    }
}

#[async_trait]
impl Outbound for Tsubasa {
    fn info(&self) -> &OutboundInfo {
        &self.info
    }

    async fn connect(&self, cx: &DialCx<'_>, dst: &Address) -> io::Result<BoxStream> {
        let session = self.session(cx).await?;
        if self.opts.streams_tcp && session.client.capabilities().streams {
            return Ok(Box::new(stream::TsubasaStream::open(session, dst)?));
        }
        packet::connect(session, cx, dst, &self.inner, self.packet_mtu()).await
    }

    async fn associate(
        &self,
        cx: &DialCx<'_>,
        dst: &Address,
    ) -> io::Result<Arc<dyn PacketSession>> {
        if !self.info.udp {
            return Err(io::Error::new(
                io::ErrorKind::Unsupported,
                "UDP is disabled for this tsubasa node",
            ));
        }
        let session = self.session(cx).await?;
        if self.opts.streams_udp && session.client.capabilities().datagrams {
            return Ok(Arc::new(udp::TsubasaUdpSession::open(session, dst)?));
        }
        packet::associate(session, cx, dst, &self.inner, self.packet_mtu()).await
    }

    fn multi_destination_udp(&self) -> bool {
        true
    }

    fn reset_sessions(&self) {
        if let Some(session) = self.slot.reset() {
            session.stop();
        }
    }

    fn link_changed(&self) {
        self.reset_sessions();
    }
}

pub(crate) fn build(
    def: &ProxyDef,
    opts: &TsubasaOpts,
    ctx: &BuildCtx,
) -> Result<Arc<dyn Outbound>, BuildError> {
    Ok(Arc::new(build_with(def, opts, ctx, Library::get)?))
}

fn build_with(
    def: &ProxyDef,
    opts: &TsubasaOpts,
    ctx: &BuildCtx,
    library: LoadLibrary,
) -> Result<Tsubasa, BuildError> {
    let egress = Egress::new(&def.name, &def.common);
    let inner = if opts.tun_addr.is_empty() {
        vec![Ipv4Addr::new(10, 9, 0, 2).into()]
    } else {
        opts.tun_addr.clone()
    };
    let mut seen = HashSet::new();
    let mut ports = vec![opts.port];
    ports.extend(crate::util::parse_ports(&opts.ports)?);
    if ports.contains(&0) {
        return Err(BuildError::invalid("tsubasa ports must be nonzero"));
    }
    ports.retain(|port| seen.insert(*port));
    Ok(Tsubasa {
        info: egress.info(OutboundKind::Tsubasa, &opts.server, opts.port, opts.udp),
        egress,
        opts: opts.clone(),
        inner,
        ports,
        port_cursor: Arc::new(AtomicUsize::new(0)),
        tasks: ctx.tasks.clone(),
        slot: Arc::default(),
        library,
    })
}
