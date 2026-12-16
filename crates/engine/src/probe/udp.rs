use std::io;
use std::net::{IpAddr, SocketAddr};
use std::sync::Arc;
use std::time::Duration;

use concord_common::addr::unmap;
use concord_common::{Address, IpVersion, PacketBuf, PacketSession, recv_packet, send_packet};
use tokio::time::{Instant, timeout_at};

use super::{Prober, outbound_ip::is_public};

#[cfg(test)]
mod tests;

const SERVERS: &[&str] = &[
    "stun.voipgate.com:3478",
    "stun.sip.us:3478",
    "stun.voipbuster.com:3478",
    "stun.miwifi.com:3478",
    "stun.l.google.com:19302",
];

const INDEPENDENT: &str = "endpoint-independent";
const BY_ADDRESS: &str = "address-dependent";
const BY_PORT: &str = "address-and-port-dependent";
const UNKNOWN: &str = "unknown";

#[derive(Debug, Default)]
pub struct UdpProbeResult {
    pub status: &'static str,
    pub nat_type: &'static str,
    pub mapping: &'static str,
    pub filtering: &'static str,
    pub delay: i64,
    pub external_addr: String,
    pub server: String,
    pub error: String,
}

impl UdpProbeResult {
    fn status(status: &'static str, error: &str) -> Self {
        Self {
            status,
            error: error.into(),
            ..Self::default()
        }
    }
}

impl Prober {
    pub async fn udp(
        &self,
        proxy: &str,
        servers: &[String],
        timeout: Option<u64>,
    ) -> UdpProbeResult {
        if !self.env.knows(proxy) {
            return UdpProbeResult::status("failed", "proxy not found");
        }
        if !self.env.supports_udp(proxy) {
            return UdpProbeResult::status("disabled", "");
        }
        let budget = timeout
            .filter(|&ms| ms != 0)
            .map_or(Duration::from_secs(8), Duration::from_millis);
        let now = Instant::now();
        let deadline = now
            .checked_add(budget)
            .unwrap_or(now + Duration::from_secs(8));
        let Ok(Ok(_permit)) = timeout_at(deadline, self.slots.acquire()).await else {
            return UdpProbeResult::status("timeout", "");
        };
        let defaults = if servers.is_empty() { SERVERS } else { &[] };
        let mut fallback = None;
        let mut timed_out = false;
        let mut error = String::new();
        for server in servers
            .iter()
            .map(String::as_str)
            .chain(defaults.iter().copied())
        {
            let remaining = deadline.saturating_duration_since(Instant::now());
            if remaining.is_zero() {
                timed_out = true;
                break;
            }
            if fallback.is_some() && remaining < Duration::from_millis(1500) {
                break;
            }
            let Some(dst) = Address::parse(server).filter(|a| {
                a.port() != 0
                    && a.domain()
                        .is_none_or(|s| !s.is_empty() && !s.contains(char::is_whitespace))
            }) else {
                error = "invalid STUN server".into();
                continue;
            };
            let mut candidates = Vec::new();
            if dst.domain().is_some() {
                let lookup = timeout_at(deadline, self.env.packet_ips(&dst, proxy)).await;
                if let Ok(Ok((version, ips))) = lookup {
                    let families = match version {
                        IpVersion::Ipv4 => [Some(IpVersion::Ipv4), None],
                        IpVersion::Ipv6 => [Some(IpVersion::Ipv6), None],
                        IpVersion::Ipv6Prefer => [Some(IpVersion::Ipv6), Some(IpVersion::Ipv4)],
                        _ => [Some(IpVersion::Ipv4), Some(IpVersion::Ipv6)],
                    };
                    for ip in families.into_iter().flatten().filter_map(|v| ips.first(v)) {
                        candidates.push(Some(ip));
                    }
                }
            }
            if candidates.is_empty() {
                // Leave an unresolved name to the adapter's own UDP resolver or session.
                candidates.push(None);
            }
            for resolved in candidates {
                if Instant::now() >= deadline {
                    timed_out = true;
                    break;
                }
                let dial = timeout_at(deadline, self.env.dial_packet(&dst, proxy, resolved)).await;
                let open = match dial {
                    Ok(Ok(None)) => {
                        return fallback.unwrap_or_else(|| UdpProbeResult::status("disabled", ""));
                    }
                    Ok(Ok(Some(open))) => open,
                    Ok(Err(e)) => {
                        timed_out |= e.kind() == io::ErrorKind::TimedOut;
                        error = e.to_string();
                        continue;
                    }
                    Err(_) => {
                        timed_out = true;
                        break;
                    }
                };
                let session = Session {
                    wire: open.session,
                    deadline,
                };
                match session
                    .probe(server, &open.peer, open.multi_destination)
                    .await
                {
                    Ok((result, true)) => return result,
                    Ok((result, false)) => {
                        fallback.get_or_insert(result);
                    }
                    Err(e) => {
                        timed_out |= e.kind() == io::ErrorKind::TimedOut;
                        error = e.to_string();
                    }
                }
            }
        }
        fallback.unwrap_or_else(|| {
            UdpProbeResult::status(if timed_out { "timeout" } else { "failed" }, &error)
        })
    }
}

struct Session {
    wire: Arc<dyn PacketSession>,
    deadline: Instant,
}

impl Drop for Session {
    fn drop(&mut self) {
        self.wire.close();
    }
}

impl Session {
    async fn probe(
        &self,
        server: &str,
        dst: &Address,
        multi: bool,
    ) -> io::Result<(UdpProbeResult, bool)> {
        let start = Instant::now();
        let first = self
            .exchange(dst, 0, true)
            .await?
            .ok_or(io::ErrorKind::TimedOut)?;
        let mapped = first
            .mapped
            .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "invalid STUN response"))?;
        let mut result = UdpProbeResult {
            status: "supported",
            nat_type: UNKNOWN,
            mapping: UNKNOWN,
            filtering: UNKNOWN,
            delay: i64::try_from(start.elapsed().as_millis())
                .unwrap_or(i64::MAX)
                .max(1),
            external_addr: mapped.to_string(),
            server: server.into(),
            error: String::new(),
        };
        let Some(primary) = first
            .from
            .or_else(|| dst.ip().map(|ip| SocketAddr::new(ip, dst.port())))
            .or(first.origin)
        else {
            return Ok((result, !multi));
        };
        let Some(other) = first
            .other
            .filter(|&alt| multi && first.matches(primary) && usable(primary, alt))
        else {
            return Ok((result, !multi));
        };

        // RFC 5780 §4.4–5: contacting the other IP first would punch a hole in the filter.
        result.filtering = self.filtering(dst, primary, other).await;
        let second = SocketAddr::new(other.ip(), primary.port());
        let Some(next) = self.mapping(second).await else {
            return Ok((result, !multi));
        };
        if next == mapped {
            result.mapping = INDEPENDENT;
            result.nat_type = match result.filtering {
                INDEPENDENT => "full-cone",
                BY_ADDRESS => "restricted-cone",
                BY_PORT => "port-restricted-cone",
                _ => UNKNOWN,
            };
        } else {
            result.nat_type = "symmetric";
            result.mapping = match self.mapping(other).await {
                Some(last) if last == next => BY_ADDRESS,
                Some(_) => BY_PORT,
                None => UNKNOWN,
            };
        }
        Ok((result, true))
    }

    async fn mapping(&self, peer: SocketAddr) -> Option<SocketAddr> {
        let response = self
            .exchange(&Address::Socket(peer), 0, false)
            .await
            .ok()??;
        response.mapped.filter(|_| response.matches(peer))
    }

    async fn filtering(
        &self,
        dst: &Address,
        primary: SocketAddr,
        other: SocketAddr,
    ) -> &'static str {
        match self.exchange(dst, 6, false).await {
            Ok(Some(r)) if r.matches(other) => return INDEPENDENT,
            Ok(None) => {}
            _ => return UNKNOWN,
        }
        match self.exchange(dst, 2, false).await {
            Ok(Some(r)) if r.matches(SocketAddr::new(primary.ip(), other.port())) => BY_ADDRESS,
            Ok(None) => BY_PORT,
            _ => UNKNOWN,
        }
    }

    // Only a full step of silence counts as filtering. A short budget or IO error does not.
    async fn exchange(&self, dst: &Address, flags: u32, first: bool) -> io::Result<Option<Reply>> {
        let (step, retry) = if first { (1800, 800) } else { (1100, 500) };
        let start = Instant::now();
        let end = start + Duration::from_millis(step);
        let request = request(rand::random(), flags);
        for until in [start + Duration::from_millis(retry), end] {
            let limit = self.deadline.min(until);
            if Instant::now() >= limit {
                return Err(io::ErrorKind::TimedOut.into());
            }
            let mut packet = PacketBuf::with_headroom(self.wire.headroom());
            packet.extend_from_slice(&request);
            timeout_at(limit, send_packet(self.wire.as_ref(), &mut packet, dst))
                .await
                .map_err(|_| io::ErrorKind::TimedOut)??;
            while Instant::now() < limit {
                tokio::task::consume_budget().await;
                let Ok(received) = timeout_at(limit, recv_packet(self.wire.as_ref())).await else {
                    break;
                };
                let (packet, from) = received?;
                if let Some(mut reply) = decode(packet.as_slice(), &request) {
                    reply.from = from.ip().map(|ip| SocketAddr::new(unmap(ip), from.port()));
                    if first
                        && (from.port() != dst.port()
                            || dst.ip().is_some_and(|ip| Some(ip) != from.ip()))
                    {
                        continue;
                    }
                    return if reply.success {
                        Ok(Some(reply))
                    } else {
                        Err(io::Error::new(
                            io::ErrorKind::InvalidData,
                            "STUN binding error",
                        ))
                    };
                }
            }
            if limit < until {
                return Err(io::ErrorKind::TimedOut.into());
            }
        }
        Ok(None)
    }
}

fn usable(primary: SocketAddr, other: SocketAddr) -> bool {
    primary.is_ipv4() == other.is_ipv4()
        && primary.ip() != other.ip()
        && other.port() != 0
        && primary.port() != other.port()
        && if primary.ip().is_loopback() {
            other.ip().is_loopback()
        } else {
            is_public(other.ip())
        }
}

#[derive(Debug, Default)]
struct Reply {
    success: bool,
    mapped: Option<SocketAddr>,
    origin: Option<SocketAddr>,
    other: Option<SocketAddr>,
    from: Option<SocketAddr>,
}

impl Reply {
    fn matches(&self, expected: SocketAddr) -> bool {
        self.from.or(self.origin) == Some(expected) && self.origin.is_none_or(|a| a == expected)
    }
}

fn request(transaction: [u8; 12], flags: u32) -> Vec<u8> {
    let mut out = vec![
        0,
        1,
        0,
        if flags == 0 { 0 } else { 8 },
        0x21,
        0x12,
        0xa4,
        0x42,
    ];
    out.extend_from_slice(&transaction);
    if flags != 0 {
        out.extend_from_slice(&[0, 3, 0, 4]);
        out.extend_from_slice(&flags.to_be_bytes());
    }
    out
}

fn decode(data: &[u8], request: &[u8]) -> Option<Reply> {
    let ([1, kind @ (1 | 0x11), hi, lo], rest) = data.split_first_chunk::<4>()? else {
        return None;
    };
    let (key, mut attrs) = rest.split_first_chunk::<16>()?;
    if Some(key.as_slice()) != request.get(4..20)
        || usize::from(u16::from_be_bytes([*hi, *lo])) != attrs.len()
    {
        return None;
    }
    let mut reply = Reply {
        success: *kind == 1,
        ..Reply::default()
    };
    while !attrs.is_empty() {
        let ([a, b, c, d], body) = attrs.split_first_chunk::<4>()?;
        let len = usize::from(u16::from_be_bytes([*c, *d]));
        let value = body.get(..len)?;
        attrs = body.get(len.next_multiple_of(4)..)?;
        match u16::from_be_bytes([*a, *b]) {
            0x0020 => reply.mapped = Some(address(value, Some(key))?),
            0x0001 if reply.mapped.is_none() => reply.mapped = Some(address(value, None)?),
            0x802b => reply.origin = Some(address(value, None)?),
            0x0004 if reply.origin.is_none() => reply.origin = Some(address(value, None)?),
            0x802c => reply.other = Some(address(value, None)?),
            0x0005 if reply.other.is_none() => reply.other = Some(address(value, None)?),
            _ => {}
        }
    }
    Some(reply)
}

fn address(value: &[u8], key: Option<&[u8; 16]>) -> Option<SocketAddr> {
    let ([_, family, hi, lo], bytes) = value.split_first_chunk::<4>()?;
    let mut port = u16::from_be_bytes([*hi, *lo]);
    let mut decoded = [0; 16];
    decoded.get_mut(..bytes.len())?.copy_from_slice(bytes);
    if let Some(key) = key {
        port ^= 0x2112;
        for (byte, mask) in decoded.iter_mut().zip(key) {
            *byte ^= mask;
        }
    }
    let ip = match (*family, bytes.len()) {
        (1, 4) => IpAddr::from(*decoded.first_chunk::<4>()?),
        (2, 16) => unmap(decoded.into()),
        _ => return None,
    };
    (port != 0 && !ip.is_unspecified()).then_some(SocketAddr::new(ip, port))
}
