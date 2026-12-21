use std::ffi::{c_char, c_void};

use super::{Callbacks, IO_CLOSED, LoadError};

pub(crate) fn stub_symbol(name: &str) -> Result<*const c_void, LoadError> {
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
    extern "C" fn send_to(_: i64, _: *const c_char, _: usize, _: *const u8, _: usize) -> i32 {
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
        "ctb_udp_send" => send_to as *const c_void,
        "ctb_pkt_tx" => send as *const c_void,
        _ => {
            return Err(LoadError::Symbol {
                name: crate::LIBRARY_NAME.into(),
                symbol: "ctb_*",
                cause: format!("unknown stub symbol {name}"),
            });
        }
    })
}
