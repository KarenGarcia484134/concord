use std::io;
use std::net::{IpAddr, SocketAddr};
use std::sync::Arc;
use std::task::{Context, Poll, ready};

use concord_common::packet::{PacketBuf, PacketSession, UdpTarget};
use concord_common::waiters::Ticket;
use concord_common::{Address, ConnStep, Network};
use concord_group::Touch;
use tokio::time::{Instant, timeout_at};

use super::{DIAL_TIMEOUT, Own, new_record, server_host};
use crate::flow::FlowState;
use crate::route::{Decision, route};
use crate::runtime::{Inner, PacketDial, Runtime};
use crate::table::Registration;
use crate::target::prepare;

/// A UDP session the core uses itself, with the same bookkeeping as `dial_inner`.
pub(crate) async fn associate_inner(
    inner: &Arc<Inner>,
    runtime: &Arc<Runtime>,
    own: Own<'_>,
) -> io::Result<Arc<dyn PacketSession>> {
    let mut flow = own.flow(Network::Udp, runtime)?;
    let mut decision = route(&mut flow, runtime, &own.live, Touch::Yes).await?;
    let session = associate_routed(inner, runtime, own, flow, &mut decision, None).await?;
    Ok(session)
}

pub(crate) async fn dial_packet(
    inner: &Arc<Inner>,
    runtime: &Arc<Runtime>,
    own: Own<'_>,
    resolved: Option<IpAddr>,
) -> io::Result<Option<PacketDial>> {
    let mut flow = own.flow(Network::Udp, runtime)?;
    let mut decision = route(&mut flow, runtime, &own.live, Touch::Yes).await?;
    if !decision.udp || !decision.leaf.info().udp {
        return Ok(None);
    }
    let peer = decision
        .claimed_target(&flow)
        .unwrap_or_else(|| match (own.target, resolved) {
            (Address::Domain(_, port), Some(ip)) => Address::Socket(SocketAddr::new(ip, *port)),
            _ => decision.aim(&flow),
        });
    let session = associate_routed(inner, runtime, own, flow, &mut decision, Some(peer)).await?;
    Ok(Some(PacketDial {
        peer: session.aimed.0.clone(),
        session,
        multi_destination: decision.leaf.multi_destination_udp(),
    }))
}

async fn associate_routed(
    inner: &Arc<Inner>,
    runtime: &Arc<Runtime>,
    own: Own<'_>,
    flow: FlowState,
    decision: &mut Decision,
    probe_peer: Option<Address>,
) -> io::Result<Arc<MeteredSession>> {
    let deadline = Instant::now() + DIAL_TIMEOUT;
    flow.timing.mark(ConnStep::DialStart);
    let probe = probe_peer.is_some();
    let routed = probe_peer.unwrap_or_else(|| decision.aim(&flow));
    let attempt = async {
        let prepared = prepare(runtime, &flow, decision, routed).await?;
        let cx = prepared.dial_cx(&flow, decision, deadline)?;
        let leaf = decision.leaf.as_ref();
        let resolved;
        let mut hint = prepared.udp_target(decision);
        if probe
            && let Address::Domain(host, port) = hint.addr
            && let Some(lookup) = leaf.resolve_udp(&cx, host).await
        {
            let target = lookup?;
            resolved = Address::Socket(SocketAddr::new(target.addr, *port));
            hint = UdpTarget {
                addr: &resolved,
                exit: target.exit,
            };
        }
        let (session, UdpTarget { addr, exit }) = prepared.via.associate(leaf, &cx, hint).await?;
        let addr = addr.clone();
        Ok::<_, io::Error>((session, UdpTarget { addr, exit }))
    };
    let (session, sent) = match timeout_at(deadline, attempt).await {
        Ok(result) => result?,
        Err(_) => return Err(io::Error::from(io::ErrorKind::TimedOut)),
    };
    flow.timing.mark(ConnStep::DialEnd);
    let destination = server_host(&decision.leaf.info().addr);
    let record = new_record(&flow, decision, destination, sent.addr.ip());
    let registration = inner.table.register(record, 0);
    Ok(Arc::new(MeteredSession {
        inner: session,
        registration,
        aimed: (
            if probe {
                sent.addr.clone()
            } else {
                own.target.clone()
            },
            sent,
        ),
    }))
}

struct MeteredSession {
    inner: Arc<dyn PacketSession>,
    registration: Registration,
    /// Sends to the original target must keep the address and exit permission chosen together.
    aimed: (Address, UdpTarget<Address>),
}

impl PacketSession for MeteredSession {
    fn poll_send_with(
        &self,
        cx: &mut Context<'_>,
        ticket: Option<&mut Ticket>,
        pkt: &mut PacketBuf,
        dst: &Address,
    ) -> Poll<io::Result<()>> {
        let bytes = pkt.len() as u64;
        let (original, target) = &self.aimed;
        let sent = ready!(if dst != original {
            self.inner.poll_send_with(cx, ticket, pkt, dst)
        } else if let Address::Socket(addr) = target.addr {
            let exit = target.exit;
            self.inner
                .poll_target_with(cx, ticket, pkt, UdpTarget { addr, exit })
        } else {
            self.inner.poll_send_with(cx, ticket, pkt, &target.addr)
        });
        if sent.is_ok() {
            self.registration.tracked().uploaded(bytes);
        }
        Poll::Ready(sent)
    }

    fn poll_recv(&self, cx: &mut Context<'_>, buf: &mut PacketBuf) -> Poll<io::Result<Address>> {
        let received = ready!(self.inner.poll_recv(cx, buf));
        if received.is_ok() {
            self.registration.tracked().downloaded(buf.len() as u64);
        }
        Poll::Ready(received)
    }

    fn headroom(&self) -> usize {
        self.inner.headroom()
    }

    fn close(&self) {
        self.inner.close();
    }
}

#[cfg(test)]
mod tests {
    use concord_common::{FlowMeta, InboundInfo, InboundKind, NullSink, PacketSessionExt as _};

    use super::*;
    use crate::table::ConnTable;

    /// A send that never completes: it keeps a waker without a ticket until a wake that
    /// never comes.
    #[derive(Default)]
    struct Kept(concord_common::waiters::Waiters);

    impl PacketSession for Kept {
        fn poll_send_with(
            &self,
            cx: &mut Context<'_>,
            ticket: Option<&mut Ticket>,
            _pkt: &mut PacketBuf,
            _dst: &Address,
        ) -> Poll<io::Result<()>> {
            self.0.register(ticket, cx.waker());
            Poll::Pending
        }

        fn poll_recv(
            &self,
            _cx: &mut Context<'_>,
            _buf: &mut PacketBuf,
        ) -> Poll<io::Result<Address>> {
            Poll::Pending
        }
    }

    #[tokio::test]
    async fn a_dropped_send_withdraws_its_waiter_through_the_meter() {
        struct Unwoken;
        #[allow(
            clippy::manual_noop_waker,
            reason = "the test counts who holds the waker"
        )]
        impl std::task::Wake for Unwoken {
            fn wake(self: Arc<Self>) {}
        }

        let table = ConnTable::new(Arc::new(NullSink), crate::test_tasks());
        let socket = Address::new("192.0.2.1", 53);
        let named = Address::new("example.com", 53);
        for (aimed, dst) in [
            (socket.clone(), socket.clone()),
            (named.clone(), named.clone()),
            (socket, named),
        ] {
            let state = FlowState::new(FlowMeta {
                dscp: 0,
                network: Network::Udp,
                inbound: InboundInfo::new(InboundKind::Inner),
                src: std::net::SocketAddr::from(([0, 0, 0, 0], 0)),
                dst: aimed.clone(),
            });
            let record = Arc::new(concord_common::ConnRecord::new(
                state.conn_meta(String::new()),
                Box::new([]),
                Box::new([]),
                Arc::from(""),
                Arc::from(""),
                false,
                0,
            ));
            let session = MeteredSession {
                inner: Arc::new(Kept::default()),
                registration: table.register(record, 0),
                aimed: (
                    aimed.clone(),
                    UdpTarget {
                        addr: aimed,
                        exit: false,
                    },
                ),
            };
            let waiter = Arc::new(Unwoken);
            let waker = std::task::Waker::from(waiter.clone());
            let mut pkt = PacketBuf::from_slice(b"waits");
            let mut send = session.send(&mut pkt, &dst);
            assert!(
                send.as_mut()
                    .poll(&mut Context::from_waker(&waker))
                    .is_pending()
            );
            assert!(Arc::strong_count(&waiter) > 2);
            drop((send, waker));
            assert_eq!(Arc::strong_count(&waiter), 1);
        }
    }
}
