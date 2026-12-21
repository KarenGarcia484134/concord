use std::io;
use std::sync::Mutex;
use std::task::{Context, Poll, Waker, ready};

use concord_common::sync::lock;
use concord_common::waiters::Ticket;
use concord_common::{Address, PacketBuf, PacketSession};
use concord_tsnet::tsubasa::TsubasaUdp;
use indexmap::{IndexMap, map::Entry};

use super::Lease;

enum Flows {
    FullCone(TsubasaUdp),
    Legacy {
        flows: IndexMap<Address, TsubasaUdp>,
        cursor: usize,
    },
}

struct State {
    open: Option<(Flows, Lease)>,
    receiver: Option<Waker>,
}

pub(super) struct TsubasaUdpSession {
    state: Mutex<State>,
}

impl TsubasaUdpSession {
    pub(super) fn open(session: Lease, dst: &Address) -> io::Result<Self> {
        let flows = if session.client.capabilities().udp_ex {
            Flows::FullCone(session.client.open_udp("*")?)
        } else {
            let flow = session.client.open_udp(&dst.to_string())?;
            Flows::Legacy {
                flows: IndexMap::from([(dst.clone(), flow)]),
                cursor: 0,
            }
        };
        Ok(Self {
            state: Mutex::new(State {
                open: Some((flows, session)),
                receiver: None,
            }),
        })
    }

    fn send(&self, dst: &Address, data: &[u8]) -> io::Result<()> {
        let mut state = lock(&self.state);
        let mut changed = false;
        let Some((flows, session)) = state.open.as_mut() else {
            return Err(io::ErrorKind::BrokenPipe.into());
        };
        let flow = match flows {
            Flows::FullCone(flow) => flow,
            Flows::Legacy { flows, .. } => match flows.entry(dst.clone()) {
                Entry::Occupied(entry) => entry.into_mut(),
                Entry::Vacant(entry) => {
                    changed = true;
                    entry.insert(session.client.open_udp(&dst.to_string())?)
                }
            },
        };
        let result = flow.send_to(dst, data);
        let wake = if changed { state.receiver.take() } else { None };
        drop(state);
        if let Some(w) = wake {
            w.wake();
        }
        result
    }

    fn recv(&self, cx: &mut Context<'_>) -> Poll<io::Result<(Address, Vec<u8>)>> {
        let mut state = lock(&self.state);
        state.receiver = Some(cx.waker().clone());
        match state.open.as_mut() {
            Some((Flows::FullCone(flow), _)) => flow.poll_recv(cx),
            Some((Flows::Legacy { flows, cursor }, session)) => {
                if !flows.is_empty() {
                    let mut pos = *cursor % flows.len();
                    let mut remaining = flows.len();
                    while remaining > 0 && !flows.is_empty() {
                        remaining -= 1;
                        let index = pos % flows.len();
                        match flows[index].poll_recv(cx) {
                            Poll::Ready(Ok(packet)) => {
                                *cursor = index + 1;
                                return Poll::Ready(Ok(packet));
                            }
                            Poll::Ready(Err(_)) => {
                                flows.shift_remove_index(index);
                                if !flows.is_empty() {
                                    pos = index % flows.len();
                                }
                            }
                            Poll::Pending => {
                                pos = (index + 1) % flows.len();
                            }
                        }
                    }
                    *cursor = pos;
                }
                if flows.is_empty() && !session.usable() {
                    Poll::Ready(Err(io::ErrorKind::BrokenPipe.into()))
                } else {
                    Poll::Pending
                }
            }
            None => Poll::Ready(Err(io::ErrorKind::BrokenPipe.into())),
        }
    }
}

impl PacketSession for TsubasaUdpSession {
    fn poll_send_with(
        &self,
        _: &mut Context<'_>,
        _: Option<&mut Ticket>,
        pkt: &mut PacketBuf,
        dst: &Address,
    ) -> Poll<io::Result<()>> {
        Poll::Ready(self.send(dst, pkt.as_slice()))
    }

    fn poll_recv(&self, cx: &mut Context<'_>, buf: &mut PacketBuf) -> Poll<io::Result<Address>> {
        let (src, data) = ready!(self.recv(cx))?;
        buf.clear();
        if data.len() > buf.spare_mut().len() {
            return Poll::Ready(Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "tsubasa datagram exceeds packet buffer",
            )));
        }
        buf.extend_from_slice(&data);
        Poll::Ready(Ok(src))
    }

    fn close(&self) {
        let mut state = lock(&self.state);
        let open = state.open.take();
        let wake = state.receiver.take();
        drop(state);
        drop(open);
        if let Some(w) = wake {
            w.wake();
        }
    }
}
