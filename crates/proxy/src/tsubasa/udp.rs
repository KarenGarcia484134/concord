use std::io;
use std::sync::Arc;
use std::task::{Context, Poll, ready};

use concord_common::waiters::Ticket;
use concord_common::{Address, PacketBuf, PacketSession};
use concord_tsnet::tsubasa::TsubasaUdp;

use super::Session;

pub(super) struct TsubasaUdpSession {
    udp: TsubasaUdp,
    dst: Address,
    _session: Arc<Session>,
}

impl TsubasaUdpSession {
    pub(super) fn open(session: Arc<Session>, dst: &Address) -> io::Result<Self> {
        let udp = session.client.open_udp(&dst.to_string())?;
        Ok(Self {
            udp,
            dst: dst.clone(),
            _session: session,
        })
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
        if *dst != self.dst {
            return Poll::Ready(Err(io::Error::new(
                io::ErrorKind::InvalidInput,
                "tsubasa UDP flow has a fixed destination",
            )));
        }
        Poll::Ready(self.udp.send(pkt.as_slice()))
    }

    fn poll_recv(&self, cx: &mut Context<'_>, buf: &mut PacketBuf) -> Poll<io::Result<Address>> {
        let data = ready!(self.udp.poll_recv(cx))?;
        buf.clear();
        if data.len() > buf.spare_mut().len() {
            return Poll::Ready(Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "tsubasa datagram exceeds packet buffer",
            )));
        }
        buf.extend_from_slice(&data);
        Poll::Ready(Ok(self.dst.clone()))
    }

    fn close(&self) {
        self.udp.close();
    }
}
