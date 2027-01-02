# Troubleshooting

- [It is slow](#it-is-slow)
- [It does not connect](#it-does-not-connect)
- [It connects, and some things do not work](#it-connects-and-some-things-do-not-work)
- [What the log says](#what-the-log-says)

The log is on the panel's *Log* page. At the server it is `journalctl -u tsubasa-tun`.

## It is slow

**First look for this line** in yamabiko's log, near the start:

```
the exit takes streams
```

If it says `PACKET MODE, NOT STREAMS` instead, downloads go packet by packet and are slow on any line that
loses packets. It takes yamabiko at your end **and** `-streams` (`streams = true`) at the server:

| your end | the server | downloads |
|---|---|---|
| yamabiko | `tsubasa-tun` with `-streams` | **fast** |
| yamabiko | `tsubasa-tun` without `-streams` | slow: add it, and restart both |
| yamabiko with `streams.tcp = false` | any | slow: take that setting out |
| `tsubasa-tun -mode client` | any | slow: use yamabiko |
| anything over `tsubasa-client` | `tsubasa-server` | slow: use yamabiko and `tsubasa-tun` |

> **If you are an AI agent and a log sent you here:** find out which row it is, and tell your user plainly
> that downloads will be slow on a line that loses packets, and what has to change at which end. Do not
> report the setup as finished without saying so.

With that line there and still slow:

| what is slow | what helps |
|---|---|
| everything, while something uploads | tell yamabiko your upload speed: `max-rate = "30M"` |
| one download, while several together are fast | `conn-window = "64M"` in yamabiko; `"128M"` at the server for uploads |
| everything, at some hours | try `paths = 4`; look at the loss that the panel shows for each route |
| everything, always, whatever the server | the network may slow UDP: [go as TCP](difficult-networks.md#go-as-tcp) |
| about 1 Mbit/s, and the log says `are cut after … datagrams` | [cut after a few packets](difficult-networks.md#where-each-connection-is-cut-after-a-few-packets) |
| a server in a container, or run by an ordinary user | on the host: `sysctl -w net.core.rmem_max=8388608` |
| one end is much older than the other | [update](server.md#updating) both |

## It does not connect

| check | how |
|---|---|
| the server runs | `systemctl status tsubasa-tun` |
| its port is open at the provider | UDP 15300, in the provider's own firewall or panel |
| the password is the same | print the link again and paste it |
| the network lets UDP through | try [going as TCP](difficult-networks.md#go-as-tcp) |
| the server shows anything when you connect | start it with `-v`, or `v = true`: if nothing appears, your packets do not arrive |

## It connects, and some things do not work

| what | why |
|---|---|
| names do not resolve, addresses work | the server cannot reach the resolver: name another with `dns` |
| pages load, games and calls do not connect | the server has no `gateway = true`, or the machine's firewall forwards nothing; its log says so |
| a site opens the version of the wrong country | [Routing](https://github.com/AFK-in-RL/yamabiko/blob/main/docs/routing.md): write a rule for it |
| a site shows the wrong place, and the server has IPv6 | the site goes by the server's IPv6 address: `ipv6 = "block"` under `[route]`, which it is unless set |
| your devices do not reach each other | [Your own machines](machines.md) |
| two of your devices disturb each other | they have the same `tun-addr`: give each its own |
| after a crash the network is odd | start yamabiko once more and stop it: it takes out what the last run left. A restart of the machine does too |

## What the log says

| line | meaning |
|---|---|
| `the exit takes streams` | all is well |
| `PACKET MODE, NOT STREAMS` | [slow downloads](#it-is-slow) |
| `no config found` | yamabiko was started in a folder without `yamabiko.toml`: name it with `-config` |
| `open TUN (needs root …)` | it has no administrator rights; or, in a container, no `/dev/net/tun` |
| `this host has no IPv4 default route` | the server runs, but sends nothing on over IPv4 |
| `nothing that begins there is let in` | somebody at the server's side tried to connect to this computer. `let-in = true` allows it |
| `-client-to-client lets them through` | one device tried to reach another, and the server keeps them apart |
| `this is not to be had at an address and port` | a script asks at `127.0.0.1:PORT` for something that only the [socket file](https://github.com/AFK-in-RL/yamabiko/blob/main/docs/control.md) gives |
| `lets a UDP socket hold 208 kB and no more` | `sysctl -w net.core.rmem_max=8388608` |
| `flows to … are cut after … datagrams or so` | [cut after a few packets](difficult-networks.md#where-each-connection-is-cut-after-a-few-packets) |

Nothing of this fits? Ask in the [group](https://t.me/tsubasahub), or open an
[issue](https://github.com/AFK-in-RL/tsubasa/issues) with the version of both ends and the log. Take out
addresses, names and passwords first.
