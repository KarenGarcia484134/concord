use std::net::IpAddr;

use super::{ConfigError, Fields, R, TsubasaOpts, quarantine, server_port};

pub(super) fn parse_tsubasa(f: &mut Fields<'_>) -> R<TsubasaOpts> {
    let (server, port) = server_port(f)?;
    let paths = f.opt_u16("paths")?.unwrap_or(1);
    if !(1..=16).contains(&paths) {
        return Err(ConfigError::new("'paths': expected 1 through 16").into());
    }
    let opts = TsubasaOpts {
        server,
        port,
        ports: f.string("ports")?,
        password: f.req_string("password")?,
        transport: f.opt_string("transport")?.unwrap_or_else(|| "udp".into()),
        obfs: f.boolean("obfs")?,
        obfs_prefix: f.string("obfs-prefix")?,
        look: f.string("look")?,
        hello: f.string("hello")?,
        sni: f.string("sni")?,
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
        max_rate: f.string("max-rate")?,
        hop: f.string("hop")?,
        keepalive: f.string("keepalive")?,
        streams_tcp: f.opt_bool("streams-tcp")?.unwrap_or(true),
        streams_udp: f.opt_bool("streams-udp")?.unwrap_or(true),
        udp: f.opt_bool("udp")?.unwrap_or(true),
        tun_addr: inner_addresses(&f.string("tun-addr")?)?,
        via: f.string("via")?,
    };
    validate(&opts)?;
    Ok(opts)
}

fn validate(o: &TsubasaOpts) -> R<()> {
    match o.transport.as_str() {
        "tcp" => return quarantine("'transport: tcp' was removed upstream in tsubasa 312"),
        "faketcp" | "faketcp-auto" | "auto" => {
            return quarantine("'transport': Fake TCP is not supported by this core");
        }
        _ => {}
    }
    if o.look == "tls" {
        return quarantine("'look: tls' requires Fake TCP, which this core does not support");
    }
    let invalid = match o.transport.as_str() {
        _ if o.password.is_empty() => "'password': required",
        _ if o.port == 0 => "'port': expected a nonzero port",
        "udp" => match o.look.as_str() {
            "" => "",
            "quic" if o.obfs => "'look': cannot be combined with 'obfs'",
            "quic" => "",
            _ => "'look': expected quic or an empty value",
        },
        _ => "'transport': expected udp",
    };
    let invalid = if !invalid.is_empty() {
        invalid
    } else if !matches!(o.obfs_prefix.as_str(), "" | "none" | "tls") {
        "'obfs-prefix': expected none or tls"
    } else if !matches!(o.hello.as_str(), "" | "browser") {
        "'hello': expected browser or an empty value"
    } else if !matches!(
        o.policy.trim().to_ascii_lowercase().as_str(),
        "" | "auto" | "padup" | "pad-up" | "pad" | "split"
    ) {
        "'policy': expected auto, padup or split"
    } else if !o.via.is_empty() && o.via == o.password {
        "'via': the relay chain needs its own password"
    } else if o.fec_gen > 1024 || o.fec_min > if o.fec_gen == 0 { 16 } else { o.fec_gen } {
        "'fec-gen' or 'fec-min': exceeds the relay generation limit"
    } else if !o.fec_target.is_empty()
        && !o
            .fec_target
            .parse::<f64>()
            .is_ok_and(|target| (0.0..1.0).contains(&target))
    {
        "'fec-target': expected a value in [0, 1)"
    } else {
        return Ok(());
    };
    Err(ConfigError::new(invalid).into())
}

fn inner_addresses(text: &str) -> Result<Vec<IpAddr>, ConfigError> {
    let invalid = || {
        ConfigError::new(
            "'tun-addr': expected one address per IP family, with optional CIDR prefixes",
        )
    };
    let mut addrs: Vec<IpAddr> = Vec::new();
    for addr in text
        .split(',')
        .map(str::trim)
        .filter(|addr| !addr.is_empty())
    {
        let (host, prefix) = addr
            .split_once('/')
            .map_or((addr, None), |(host, prefix)| (host, Some(prefix)));
        let ip: IpAddr = host.parse().map_err(|_| invalid())?;
        let bits = if ip.is_ipv4() { 32 } else { 128 };
        if prefix.is_some_and(|p| p.parse::<u8>().map_or(true, |n| n > bits))
            || addrs.iter().any(|addr| addr.is_ipv4() == ip.is_ipv4())
        {
            return Err(invalid());
        }
        addrs.push(ip);
    }
    Ok(addrs)
}

#[cfg(test)]
mod tests {
    use crate::{Capabilities, ProxyParse, parse_proxy};
    use serde_json::json;

    #[test]
    #[allow(clippy::unwrap_used, reason = "test fixture objects")]
    fn quarantines_unsupported_tsubasa_modes() {
        for extra in [
            json!({"transport": "tcp"}),
            json!({"transport": "auto"}),
            json!({"look": "tls", "sni": "example.com"}),
            json!({"transport": "faketcp"}),
            json!({"transport": "faketcp-auto"}),
        ] {
            let mut node = json!({"type": "tsubasa", "name": "test", "server": "example.com", "port": 443, "password": "test"});
            let node = node.as_object_mut().unwrap();
            node.extend(extra.as_object().unwrap().clone());
            assert!(
                matches!(
                    parse_proxy(node, &Capabilities::full()),
                    Ok(ProxyParse::Quarantined { .. })
                ),
                "{node:?}"
            );
        }
    }

    #[test]
    #[allow(clippy::unwrap_used, reason = "test fixture objects")]
    fn accepts_quic_look_without_sni() {
        let node = json!({"type": "tsubasa", "name": "test", "server": "example.com", "port": 443, "password": "test", "look": "quic"});
        let node = node.as_object().unwrap();
        assert!(matches!(
            parse_proxy(node, &Capabilities::full()),
            Ok(ProxyParse::Ok(_))
        ));
    }

    #[test]
    #[allow(clippy::unwrap_used, reason = "test fixture objects")]
    fn rejects_invalid_tsubasa_options() {
        for extra in [
            json!({"sni": "example.com", "look": "quic", "obfs": true}),
            json!({"transport": "invalid"}),
            json!({"look": "invalid"}),
            json!({"hello": "invalid"}),
            json!({"obfs-prefix": "invalid"}),
            json!({"policy": "invalid"}),
            json!({"paths": 17}),
            json!({"fec-target": "NaN"}),
            json!({"fec-target": 1}),
            json!({"tun-addr": "10.9.0.2/24,10.9.0.3/24"}),
            json!({"tun-addr": "fd09::2/129"}),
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
