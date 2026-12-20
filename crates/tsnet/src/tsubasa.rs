use std::collections::{HashMap, VecDeque};
use std::ffi::{c_char, c_void};
use std::io;
use std::sync::atomic::{AtomicI64, Ordering};
use std::sync::{Arc, Mutex};
use std::task::{Context, Poll, Waker, ready};

use concord_common::RawSocket;
use concord_common::sync::lock;

use crate::{
    EVENT_DEBUG, EVENT_ERROR, EVENT_LOG, Event, IO_AGAIN, IO_CLOSED, Library, LoadError,
    StartError, bytes, guarded, text,
};

pub trait TsubasaHost: Send + Sync + 'static {
    fn prepare_socket(&self, fd: RawSocket, ipv6: bool, datagram: bool, addr: &str) -> bool;

    fn event(&self, _: Event<'_>) {}

    fn verbose(&self) -> bool {
        false
    }

    fn packet(&self, _: &[u8]) {}
}

type SocketCallback =
    unsafe extern "C" fn(*const c_void, i64, i32, i32, *const c_char, usize) -> i32;
type DataCallback = unsafe extern "C" fn(*const c_void, i64, *const u8, usize);
type EndCallback = unsafe extern "C" fn(*const c_void, i64, *const c_char, usize);
type Open = unsafe extern "C" fn(i64, *const c_char, usize, i64, *mut c_char, *mut usize) -> i64;

#[repr(C)]
struct Callbacks {
    user: *const Shared,
    prepare_socket: SocketCallback,
    event: unsafe extern "C" fn(*const c_void, i32, *const c_char, usize),
    verbose: unsafe extern "C" fn(*const c_void) -> i32,
    stream_rx: unsafe extern "C" fn(*const c_void, i64, *const u8, usize) -> i64,
    stream_rx_end: EndCallback,
    stream_tx_ready: unsafe extern "C" fn(*const c_void, i64),
    udp_rx: DataCallback,
    udp_rx_end: EndCallback,
    pkt_rx: unsafe extern "C" fn(*const c_void, *const u8, usize),
}

macro_rules! bindings {
    ($($name:ident: $ty:ty),+ $(,)?) => {
        pub(super) struct Bindings {
            $($name: $ty,)+
        }

        impl Bindings {
            pub(super) fn bind(
                mut lookup: impl FnMut(&'static str) -> Result<*const c_void, LoadError>,
            ) -> Result<Self, LoadError> {
                Ok(Self {
                    // SAFETY: the caller verified the ABI and every signature mirrors cts.h.
                    $($name: unsafe { std::mem::transmute::<*const c_void, $ty>(
                        lookup(concat!("ctb_", stringify!($name)))?
                    ) },)+
                })
            }
        }
    };
}

bindings! {
    start: unsafe extern "C" fn(*const c_char, usize, *const Callbacks, *mut c_char, *mut usize) -> i64,
    capabilities: unsafe extern "C" fn(i64) -> i32,
    alive: unsafe extern "C" fn(i64) -> i32,
    stop: unsafe extern "C" fn(i64),
    stream_open: Open,
    stream_write: unsafe extern "C" fn(i64, *const u8, usize) -> i64,
    stream_close_write: unsafe extern "C" fn(i64) -> i32,
    stream_rx_ready: unsafe extern "C" fn(i64),
    stream_close: unsafe extern "C" fn(i64),
    udp_open: Open,
    udp_send: unsafe extern "C" fn(i64, *const u8, usize) -> i32,
    udp_close: unsafe extern "C" fn(i64),
    pkt_tx: unsafe extern "C" fn(i64, *const u8, usize) -> i32,
}

#[cfg(any(test, feature = "test-support"))]
pub(super) fn stub_symbol(name: &str) -> Result<*const c_void, LoadError> {
    extern "C" fn start(
        _: *const c_char,
        _: usize,
        _: *const Callbacks,
        _: *mut c_char,
        len: &mut usize,
    ) -> i64 {
        *len = 0;
        -1
    }
    extern "C" fn status(_: i64) -> i32 {
        0
    }
    extern "C" fn close(_: i64) {}
    extern "C" fn open(
        _: i64,
        _: *const c_char,
        _: usize,
        _: i64,
        _: *mut c_char,
        len: &mut usize,
    ) -> i64 {
        *len = 0;
        -1
    }
    extern "C" fn write(_: i64, _: *const u8, _: usize) -> i64 {
        IO_CLOSED
    }
    extern "C" fn send(_: i64, _: *const u8, _: usize) -> i32 {
        IO_CLOSED as i32
    }
    Ok(match name {
        "ctb_start" => start as *const c_void,
        "ctb_capabilities" | "ctb_alive" | "ctb_stream_close_write" => status as *const c_void,
        "ctb_stop" | "ctb_stream_rx_ready" | "ctb_stream_close" | "ctb_udp_close" => {
            close as *const c_void
        }
        "ctb_stream_open" | "ctb_udp_open" => open as *const c_void,
        "ctb_stream_write" => write as *const c_void,
        "ctb_udp_send" | "ctb_pkt_tx" => send as *const c_void,
        _ => {
            return Err(LoadError::Symbol {
                name: crate::LIBRARY_NAME.into(),
                symbol: "ctb_*",
                cause: format!("unknown stub symbol {name}"),
            });
        }
    })
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct TsubasaCaps {
    pub streams: bool,
    pub datagrams: bool,
}

const UDP_INBOX: usize = 64;

#[derive(Default)]
struct FlowState {
    datagrams: VecDeque<Vec<u8>>,
    data: Option<(Vec<u8>, usize)>,
    rx_end: Option<String>,
    read_wake: Option<Waker>,
    write_wake: Option<Waker>,
}

struct Shared {
    host: Arc<dyn TsubasaHost>,
    next: AtomicI64,
    flows: Mutex<HashMap<i64, Arc<Mutex<FlowState>>>>,
}

impl Shared {
    fn flow(&self, id: i64) -> Option<Arc<Mutex<FlowState>>> {
        lock(&self.flows).get(&id).cloned()
    }

    fn end_all(&self) {
        let flows: Vec<_> = lock(&self.flows).values().cloned().collect();
        for flow in flows {
            let (read, write) = {
                let mut state = lock(&flow);
                state
                    .rx_end
                    .get_or_insert_with(|| "tsubasa client stopped".into());
                (state.read_wake.take(), state.write_wake.take())
            };
            wake(read);
            wake(write);
        }
    }
}

pub struct TsubasaClient {
    lib: &'static Bindings,
    handle: AtomicI64,
    shared: Arc<Shared>,
}

impl TsubasaClient {
    pub fn start(
        lib: &'static Library,
        config: &str,
        host: Arc<dyn TsubasaHost>,
    ) -> Result<Self, StartError> {
        let shared = Arc::new(Shared {
            host,
            next: AtomicI64::new(0),
            flows: Mutex::default(),
        });
        let callbacks = Callbacks {
            user: Arc::as_ptr(&shared),
            prepare_socket,
            event,
            verbose,
            stream_rx,
            stream_rx_end: flow_end,
            stream_tx_ready,
            udp_rx,
            udp_rx_end: flow_end,
            pkt_rx,
        };
        let mut why = [0u8; 512];
        let mut len = why.len();
        // SAFETY: Go copies config and callbacks before returning. Shared lives through ctb_stop.
        let handle = unsafe {
            (lib.tsubasa.start)(
                config.as_ptr().cast(),
                config.len(),
                &raw const callbacks,
                why.as_mut_ptr().cast(),
                &raw mut len,
            )
        };
        if handle <= 0 {
            return Err(StartError(
                String::from_utf8_lossy(&why[..len]).into_owned(),
            ));
        }
        Ok(Self {
            lib: &lib.tsubasa,
            handle: AtomicI64::new(handle),
            shared,
        })
    }

    fn handle(&self) -> i64 {
        self.handle.load(Ordering::Acquire)
    }

    pub fn capabilities(&self) -> TsubasaCaps {
        // SAFETY: Go looks up the handle and tolerates a stopped client.
        let caps = unsafe { (self.lib.capabilities)(self.handle()) };
        TsubasaCaps {
            streams: caps & 1 != 0,
            datagrams: caps & 2 != 0,
        }
    }

    pub fn alive(&self) -> bool {
        // SAFETY: Go looks up the handle and tolerates a stopped client.
        unsafe { (self.lib.alive)(self.handle()) != 0 }
    }

    pub fn stop(&self) {
        let handle = self.handle.swap(0, Ordering::AcqRel);
        if handle != 0 {
            // SAFETY: the swap gives this caller sole ownership of teardown and Shared stays live.
            unsafe { (self.lib.stop)(handle) };
            self.shared.end_all();
        }
    }

    fn open(&self, addr: &str, open: Open, close: unsafe extern "C" fn(i64)) -> io::Result<Flow> {
        let state = Arc::new(Mutex::new(FlowState::default()));
        let id = self.shared.next.fetch_add(1, Ordering::Relaxed);
        lock(&self.shared.flows).insert(id, state.clone());
        let mut why = [0u8; 512];
        let mut len = why.len();
        // SAFETY: Go copies addr and bounds its error write. The flow is registered before callbacks.
        let handle = unsafe {
            open(
                self.handle(),
                addr.as_ptr().cast(),
                addr.len(),
                id,
                why.as_mut_ptr().cast(),
                &raw mut len,
            )
        };
        if handle <= 0 {
            lock(&self.shared.flows).remove(&id);
            return Err(io::Error::other(
                String::from_utf8_lossy(&why[..len]).into_owned(),
            ));
        }
        Ok(Flow {
            handle,
            id,
            state,
            close,
            shared: self.shared.clone(),
        })
    }

    pub fn open_stream(&self, addr: &str) -> io::Result<TsubasaStream> {
        let flow = self.open(addr, self.lib.stream_open, self.lib.stream_close)?;
        Ok(TsubasaStream {
            flow,
            lib: self.lib,
        })
    }

    pub fn open_udp(&self, addr: &str) -> io::Result<TsubasaUdp> {
        let flow = self.open(addr, self.lib.udp_open, self.lib.udp_close)?;
        Ok(TsubasaUdp {
            flow,
            lib: self.lib,
        })
    }

    pub fn send_packet(&self, data: &[u8]) -> io::Result<()> {
        // SAFETY: Go copies data before returning and tolerates a stopped client.
        io_status(i64::from(unsafe {
            (self.lib.pkt_tx)(self.handle(), data.as_ptr(), data.len())
        }))?;
        Ok(())
    }
}

impl Drop for TsubasaClient {
    fn drop(&mut self) {
        self.stop();
    }
}

struct Flow {
    handle: i64,
    id: i64,
    state: Arc<Mutex<FlowState>>,
    shared: Arc<Shared>,
    close: unsafe extern "C" fn(i64),
}

impl Drop for Flow {
    fn drop(&mut self) {
        lock(&self.shared.flows).remove(&self.id);
        // SAFETY: this flow owns the handle and Go tolerates a stopped client.
        unsafe { (self.close)(self.handle) };
    }
}

pub struct TsubasaStream {
    flow: Flow,
    lib: &'static Bindings,
}

impl TsubasaStream {
    pub fn poll_read(&self, cx: &Context<'_>, out: &mut [u8]) -> Poll<io::Result<usize>> {
        if out.is_empty() {
            return Poll::Ready(Ok(0));
        }
        let mut state = lock(&self.flow.state);
        let Some((data, offset)) = &mut state.data else {
            return state.poll_end(cx);
        };
        let n = out.len().min(data.len() - *offset);
        out[..n].copy_from_slice(&data[*offset..*offset + n]);
        *offset += n;
        if *offset == data.len() {
            state.data = None;
            drop(state);
            // SAFETY: this flow owns the handle and Go tolerates a stopped client.
            unsafe { (self.lib.stream_rx_ready)(self.flow.handle) };
        }
        Poll::Ready(Ok(n))
    }

    pub fn poll_write(&self, cx: &Context<'_>, data: &[u8]) -> Poll<io::Result<usize>> {
        self.poll_tx(cx, || {
            // SAFETY: Go copies the accepted data before returning.
            unsafe { (self.lib.stream_write)(self.flow.handle, data.as_ptr(), data.len()) }
        })
    }

    pub fn poll_shutdown(&self, cx: &Context<'_>) -> Poll<io::Result<()>> {
        self.poll_tx(cx, || {
            // SAFETY: this flow owns the handle and Go tolerates a stopped client.
            i64::from(unsafe { (self.lib.stream_close_write)(self.flow.handle) })
        })
        .map_ok(|_| ())
    }

    fn poll_tx(&self, cx: &Context<'_>, call: impl FnOnce() -> i64) -> Poll<io::Result<usize>> {
        lock(&self.flow.state).write_wake = Some(cx.waker().clone());
        let result = call();
        if result == IO_AGAIN {
            return Poll::Pending;
        }
        Poll::Ready(io_status(result))
    }
}

pub struct TsubasaUdp {
    flow: Flow,
    lib: &'static Bindings,
}

impl TsubasaUdp {
    pub fn send(&self, data: &[u8]) -> io::Result<()> {
        // SAFETY: Go copies the datagram before returning.
        io_status(i64::from(unsafe {
            (self.lib.udp_send)(self.flow.handle, data.as_ptr(), data.len())
        }))?;
        Ok(())
    }

    pub fn poll_recv(&self, cx: &Context<'_>) -> Poll<io::Result<Vec<u8>>> {
        let mut state = lock(&self.flow.state);
        if let Some(data) = state.datagrams.pop_front() {
            return Poll::Ready(Ok(data));
        }
        ready!(state.poll_end(cx))?;
        Poll::Ready(Err(io::ErrorKind::BrokenPipe.into()))
    }

    pub fn close(&self) {
        lock(&self.flow.shared.flows).remove(&self.flow.id);
        // SAFETY: Go accepts repeated closure of the same handle.
        unsafe { (self.flow.close)(self.flow.handle) };
        let ready = {
            let mut state = lock(&self.flow.state);
            state.datagrams.clear();
            state.rx_end = Some(String::new());
            state.read_wake.take()
        };
        wake(ready);
    }
}

impl FlowState {
    fn poll_end(&mut self, cx: &Context<'_>) -> Poll<io::Result<usize>> {
        match &self.rx_end {
            Some(err) if err.is_empty() => Poll::Ready(Ok(0)),
            Some(err) => Poll::Ready(Err(io::Error::other(err.clone()))),
            None => {
                self.read_wake = Some(cx.waker().clone());
                Poll::Pending
            }
        }
    }
}

fn io_status(status: i64) -> io::Result<usize> {
    match status {
        IO_AGAIN => Err(io::Error::from(io::ErrorKind::WouldBlock)),
        IO_CLOSED => Err(io::Error::from(io::ErrorKind::BrokenPipe)),
        n if n >= 0 => Ok(n as usize),
        _ => Err(io::Error::other("tsubasa I/O failed")),
    }
}

fn wake(waker: Option<Waker>) {
    if let Some(waker) = waker {
        waker.wake();
    }
}

unsafe fn shared<'a>(user: *const c_void) -> &'a Shared {
    // SAFETY: callbacks run only while the Go client holds its gate and the owner's Arc is live.
    unsafe { &*user.cast::<Shared>() }
}

unsafe extern "C" fn prepare_socket(
    user: *const c_void,
    fd: i64,
    family: i32,
    datagram: i32,
    addr: *const c_char,
    len: usize,
) -> i32 {
    guarded(-1, || {
        // SAFETY: user and addr are borrowed for the callback.
        let (shared, addr) = unsafe { (shared(user), text(addr, len)) };
        if shared
            .host
            .prepare_socket(RawSocket(fd), family == 6, datagram != 0, addr)
        {
            0
        } else {
            -1
        }
    })
}

unsafe extern "C" fn event(user: *const c_void, kind: i32, msg: *const c_char, len: usize) {
    guarded((), || {
        // SAFETY: user and msg are borrowed for the callback.
        let (shared, msg) = unsafe { (shared(user), text(msg, len)) };
        let event = match kind {
            EVENT_LOG => Event::Log(msg),
            EVENT_ERROR => Event::Error(msg),
            EVENT_DEBUG => Event::Debug(msg),
            _ => return,
        };
        shared.host.event(event);
    });
}

unsafe extern "C" fn verbose(user: *const c_void) -> i32 {
    // SAFETY: user remains valid for the callback.
    guarded(0, || i32::from(unsafe { shared(user) }.host.verbose()))
}

unsafe extern "C" fn stream_rx(user: *const c_void, id: i64, data: *const u8, len: usize) -> i64 {
    guarded(IO_CLOSED, || {
        // SAFETY: user and data are borrowed for the callback.
        let (shared, data) = unsafe { (shared(user), bytes(data, len)) };
        let Some(flow) = shared.flow(id) else {
            return IO_CLOSED;
        };
        let ready = {
            let mut state = lock(&flow);
            if state.data.is_some() {
                return IO_AGAIN;
            }
            state.data = Some((data.to_vec(), 0));
            state.read_wake.take()
        };
        wake(ready);
        len as i64
    })
}

unsafe extern "C" fn flow_end(user: *const c_void, id: i64, err: *const c_char, len: usize) {
    guarded((), || {
        // SAFETY: user and err are borrowed for the callback.
        let (shared, err) = unsafe { (shared(user), text(err, len)) };
        if let Some(flow) = shared.flow(id) {
            let ready = {
                let mut state = lock(&flow);
                state.rx_end = Some(err.to_owned());
                state.read_wake.take()
            };
            wake(ready);
        }
    });
}

unsafe extern "C" fn stream_tx_ready(user: *const c_void, id: i64) {
    guarded((), || {
        // SAFETY: user remains valid for the callback.
        if let Some(flow) = unsafe { shared(user) }.flow(id) {
            let ready = lock(&flow).write_wake.take();
            wake(ready);
        }
    });
}

unsafe extern "C" fn udp_rx(user: *const c_void, id: i64, data: *const u8, len: usize) {
    guarded((), || {
        // SAFETY: user and data are borrowed for the callback.
        let (shared, data) = unsafe { (shared(user), bytes(data, len)) };
        let Some(flow) = shared.flow(id) else { return };
        let ready = {
            let mut state = lock(&flow);
            if state.rx_end.is_some() {
                return;
            }
            if state.datagrams.len() == UDP_INBOX {
                state.datagrams.pop_front();
            }
            state.datagrams.push_back(data.to_vec());
            state.read_wake.take()
        };
        wake(ready);
    });
}

unsafe extern "C" fn pkt_rx(user: *const c_void, data: *const u8, len: usize) {
    guarded((), || {
        // SAFETY: user and data are borrowed for the callback.
        let (shared, data) = unsafe { (shared(user), bytes(data, len)) };
        shared.host.packet(data);
    });
}
