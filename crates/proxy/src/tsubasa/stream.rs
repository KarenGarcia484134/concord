use std::io;
use std::pin::Pin;
use std::sync::Arc;
use std::task::{Context, Poll, ready};

use concord_common::{Address, Stream};
use tokio::io::{AsyncRead, AsyncWrite, ReadBuf};

use super::Session;

pub(super) struct TsubasaStream {
    inner: concord_tsnet::tsubasa::TsubasaStream,
    _session: Arc<Session>,
}

impl TsubasaStream {
    pub(super) fn open(session: Arc<Session>, dst: &Address) -> io::Result<Self> {
        let inner = session.client.open_stream(&dst.to_string())?;
        Ok(Self {
            inner,
            _session: session,
        })
    }
}

impl AsyncRead for TsubasaStream {
    fn poll_read(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        let n = ready!(self.inner.poll_read(cx, buf.initialize_unfilled()))?;
        buf.advance(n);
        Poll::Ready(Ok(()))
    }
}

impl AsyncWrite for TsubasaStream {
    fn poll_write(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        bytes: &[u8],
    ) -> Poll<io::Result<usize>> {
        self.inner.poll_write(cx, bytes)
    }

    fn poll_flush(self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        self.inner.poll_write(cx, &[]).map_ok(|_| ())
    }

    fn poll_shutdown(self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        self.inner.poll_shutdown(cx)
    }
}

impl Stream for TsubasaStream {
    concord_common::stream_policy!(inner;
        default: into_split, read_requirements, write_requirements, poll_read_buffer, poll_write_buffer,
            tcp, direct, peer_addr, needs_handshake, into_tcp);
}
