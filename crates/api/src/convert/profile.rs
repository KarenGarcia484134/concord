use concord_engine::ops::{ProfileBase, ProfileOutbound, ProfileOutbounds as EngineOutbounds};
use concord_proto::types::{OutboundRef, ProfileInspect, ProfileOutbounds};

fn count(value: usize) -> u64 {
    u64::try_from(value).unwrap_or(u64::MAX)
}

pub fn profile_inspect(base: ProfileBase) -> ProfileInspect {
    let ProfileBase {
        config,
        digest,
        match_rules,
        proxies,
        proxy_groups,
        rules,
    } = base;
    ProfileInspect {
        config,
        digest,
        match_rules,
        proxies: count(proxies),
        proxy_groups: count(proxy_groups),
        rules: count(rules),
    }
}

fn outbound_ref(outbound: ProfileOutbound) -> OutboundRef {
    let ProfileOutbound {
        name,
        kind,
        dialer_proxy,
    } = outbound;
    OutboundRef {
        name,
        kind,
        dialer_proxy,
    }
}

pub fn profile_outbounds(outbounds: EngineOutbounds) -> ProfileOutbounds {
    let EngineOutbounds {
        proxies,
        proxy_groups,
        sub_rules,
    } = outbounds;
    ProfileOutbounds {
        proxies: proxies.into_iter().map(outbound_ref).collect(),
        proxy_groups: proxy_groups.into_iter().map(outbound_ref).collect(),
        sub_rules,
    }
}

#[cfg(test)]
mod tests {
    use serde_json::json;

    use super::*;

    #[test]
    fn profile_outbounds_keep_legacy_payloads_and_emit_optional_routing_fields() {
        let old = json!({"proxies": [{"name": "p", "type": "direct"}], "proxyGroups": []});
        let parsed: ProfileOutbounds = serde_json::from_value(old.clone()).unwrap();
        assert_eq!(serde_json::to_value(parsed).unwrap(), old);

        let result = profile_outbounds(EngineOutbounds {
            proxies: vec![ProfileOutbound {
                name: "p".into(),
                kind: "direct".into(),
                dialer_proxy: Some("hop".into()),
            }],
            proxy_groups: vec![],
            sub_rules: vec!["route".into()],
        });
        assert_eq!(
            serde_json::to_value(result).unwrap(),
            json!({
                "proxies": [{"name": "p", "type": "direct", "dialerProxy": "hop"}],
                "proxyGroups": [],
                "subRules": ["route"]
            })
        );
    }
}
