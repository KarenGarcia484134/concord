use std::net::Ipv4Addr;

use super::{ConfigError, Fields, R, TsubasaOpts, server_port};

pub(super) fn parse_tsubasa(f: &mut Fields<'_>) -> R<TsubasaOpts> {
    let (server, port) = server_port(f)?;
    let paths = f.opt_u16("paths")?.unwrap_or(1);
    if !(1..=16).contains(&paths) {
        return Err(ConfigError::new("'paths': expected 1 through 16").into());
    }
    let opts = TsubasaOpts {
        server,
        port,
        password: f.req_string("password")?,
        transport: f.opt_string("transport")?.unwrap_or_else(|| "udp".into()),
        obfs: f.boolean("obfs")?,
        obfs_prefix: f.string("obfs-prefix")?,
        look: f.string("look")?,
        sni: f.string("sni")?,
        skip_cert_verify: f.boolean("skip-cert-verify")?,
        fec: f.opt_bool("fec")?.unwrap_or(true),
        fec_gen: f.u16("fec-gen")?,
        fec_min: f.u16("fec-min")?,
        fec_target: f.string("fec-target")?,
        harq: f.opt_bool("harq")?.unwrap_or(true),
        paths: paths as u8,
        mtu: f.u16("mtu")?,
        window: f.opt_string("window")?.unwrap_or_else(|| "auto".into()),
        policy: f.opt_string("policy")?.unwrap_or_else(|| "auto".into()),
        calibrate: f.opt_bool("calibrate")?.unwrap_or(true),
        pmtu: f.opt_bool("pmtu")?.unwrap_or(true),
        reorder: f.opt_bool("reorder")?.unwrap_or(true),
        cc: f.boolean("cc")?,
        cc_compete: f.boolean("cc-compete")?,
        max_rate: f.string("max-rate")?,
        hop: f.string("hop")?,
        keepalive: f.string("keepalive")?,
        streams_tcp: f.opt_bool("streams-tcp")?.unwrap_or(true),
        streams_udp: f.opt_bool("streams-udp")?.unwrap_or(true),
        udp: f.opt_bool("udp")?.unwrap_or(true),
        tun_addr: f.string("tun-addr")?,
        via: f.string("via")?,
    };
    validate(&opts)?;
    Ok(opts)
}

fn validate(o: &TsubasaOpts) -> Result<(), ConfigError> {
    let invalid = match o.transport.as_str() {
        _ if o.password.is_empty() => "'password': required",
        _ if o.port == 0 => "'port': expected a nonzero port",
        "udp" | "tcp" | "auto" => match o.look.as_str() {
            "" => "",
            "quic" | "tls" if o.obfs => "'look': cannot be combined with 'obfs'",
            "quic" | "tls" if o.sni.is_empty() => "'look': requires 'sni'",
            "tls" if o.transport == "udp" => "'look: tls' requires TCP transport",
            "quic" | "tls" => "",
            _ => "'look': expected quic or tls",
        },
        "faketcp" | "faketcp-auto" => "'transport': fake TCP is not supported by this core",
        _ => "'transport': expected udp, tcp or auto",
    };
    let invalid = if !invalid.is_empty() {
        invalid
    } else if !matches!(o.obfs_prefix.as_str(), "" | "none" | "tls") {
        "'obfs-prefix': expected none or tls"
    } else if !matches!(
        o.policy.trim().to_ascii_lowercase().as_str(),
        "" | "auto" | "padup" | "pad-up" | "pad" | "split"
    ) {
        "'policy': expected auto, padup or split"
    } else if o.transport == "tcp" && !o.via.is_empty() {
        "'via': incompatible with TCP transport"
    } else if !o.via.is_empty() && o.via == o.password {
        "'via': the relay chain needs its own password"
    } else if o.fec_gen > 1024 || o.fec_min > if o.fec_gen == 0 { 16 } else { o.fec_gen } {
        "'fec-gen' or 'fec-min': exceeds the relay generation limit"
    } else if o.paths > 1 && !matches!(o.transport.as_str(), "udp" | "auto") {
        "'paths': multiple paths require UDP transport"
    } else if o.cc_compete && !o.cc {
        "'cc-compete': requires 'cc'"
    } else if !o.fec_target.is_empty()
        && !o
            .fec_target
            .parse::<f64>()
            .is_ok_and(|target| (0.0..1.0).contains(&target))
    {
        "'fec-target': expected a value in [0, 1)"
    } else if !o.tun_addr.is_empty() && !valid_inner(&o.tun_addr) {
        "'tun-addr': expected an IPv4 address or CIDR"
    } else {
        return Ok(());
    };
    Err(ConfigError::new(invalid))
}

fn valid_inner(addr: &str) -> bool {
    let (ip, prefix) = addr.split_once('/').unwrap_or((addr, "32"));
    ip.parse::<Ipv4Addr>().is_ok() && prefix.parse::<u8>().is_ok_and(|n| n <= 32)
}

#[cfg(test)]
mod tests {
    use crate::{Capabilities, parse_proxy};
    use serde_json::json;

    #[test]
    #[allow(clippy::unwrap_used, reason = "test fixture objects")]
    fn rejects_invalid_tsubasa_options() {
        for extra in [
            json!({"look": "quic"}),
            json!({"sni": "example.com", "look": "quic", "obfs": true}),
            json!({"transport": "tcp", "via": "example.com:443"}),
            json!({"transport": "faketcp"}),
            json!({"transport": "faketcp-auto"}),
            json!({"cc-compete": true}),
            json!({"transport": "invalid"}),
            json!({"look": "invalid"}),
            json!({"obfs-prefix": "invalid"}),
            json!({"policy": "invalid"}),
            json!({"paths": 17}),
            json!({"fec-target": "NaN"}),
            json!({"fec-target": 1}),
        ] {
            let mut node = json!({"type": "tsubasa", "name": "test", "server": "example.com", "port": 443, "password": "test"});
            let node = node.as_object_mut().unwrap();
            node.extend(extra.as_object().unwrap().clone());
            assert!(
                parse_proxy(node, &Capabilities::full()).is_err(),
                "{node:?}"
            );
        }
    }
}
