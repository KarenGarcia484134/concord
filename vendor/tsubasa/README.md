<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/cover-dark.png">
    <img src="docs/cover.png" alt="tsubasa: つばさ、つなぐ！ (Tsubasa, tsunagu!)" width="100%">
  </picture>
</p>

**English** | [日本語](README.ja.md)

# tsubasa

**A VPN that stays fast when the network does not.** tsubasa carries your traffic to a server of your own over
UDP, and rebuilds lost packets instead of waiting for them to be sent again.

One download, in Mbit/s, on a test line of 1 Gbit/s and 120 ms round trip:

| packets lost, each way | WireGuard | WireGuard, TCP with BBR | **tsubasa** |
|---|---|---|---|
| none | 633 | 504 | **895** |
| 1 % | 1.3 | 407 | **721** |
| 5 % | 0.5 | 278 | **651** |
| 10 % | 0.3 | 111 | **587** |

[How this was measured](docs/measurements.md), with a script that repeats it on your own machine.

tsubasa is the server. The app for your computer or phone is **[yamabiko](https://github.com/AFK-in-RL/yamabiko)**: Windows,
macOS, Linux, Android and iPhone.

## Get started

You need a Linux server with root, and ten minutes.

**1. Start the server.** Take `tsubasa-tun` from the
[latest release](https://github.com/AFK-in-RL/tsubasa/releases/latest) and run it as root:

```sh
export TSUBASA_PASSWORD='a long random secret'
tsubasa-tun -mode server -tun-addr 10.9.0.1/24 -gateway -fec -streams -multi
```

If your provider has a firewall of its own, open UDP port 15300 there.

**2. Print the link for your devices.** The same command, with the address of the server at the end:

```sh
tsubasa-tun -mode server -tun-addr 10.9.0.1/24 -gateway -fec -streams -multi -link 203.0.113.5
```

**3. Install [yamabiko](https://github.com/AFK-in-RL/yamabiko)**, paste the link, press **Start service**.

That is all. To have the server start with the machine, give each person a password, or update it without
cutting anybody off, see [Running a server](docs/server.md).

## What it does

- **Rebuilds what is lost.** Extra packets let the other end work out the missing ones. It sends as many as
  the line needs at the moment; on a clean line that is almost none.
- **Uses several routes at once.** One session runs over several ports or addresses. Each end measures every
  route, and uses the ones that do best.
- **Keeps downloads fast.** TCP ends at yamabiko and starts again at the server, so loss on the way between
  them does not slow it down.
- **Gets through difficult networks.** It can look like a browser's HTTP/3 or go as TCP, and it keeps going
  where a network cuts every connection after a few packets. [More](docs/difficult-networks.md)
- **Joins your own machines.** `http://nas.internal`, `ssh server`: directly where the routers allow it,
  without a central server. [More](docs/machines.md)
- **Updates in place.** Open connections go on in the new version.
- **Encrypts everything**, with a key exchange that also resists quantum computers.

## Documentation

| I want to… | |
|---|---|
| run a server, for myself or for others | [Running a server](docs/server.md) |
| reach my own machines from anywhere | [Your own machines](docs/machines.md) |
| get through a network that slows, cuts or blocks UDP | [Difficult networks](docs/difficult-networks.md) |
| carry one application's UDP, such as WireGuard or a game | [One application](docs/udp.md) |
| find out why it is slow or does not connect | [Troubleshooting](docs/troubleshooting.md) |
| know how it works, and what was measured | [How it works](docs/how-it-works.md), [Measurements](docs/measurements.md) |
| write another implementation | [The protocol](PROTOCOL.md) |
| know what it protects, and how | [Threat model](THREAT-MODEL.md) |
| see what changed | [Changelog](CHANGELOG.md) |

## The programs

| | runs on | |
|---|---|---|
| [`yamabiko`](https://github.com/AFK-in-RL/yamabiko) | your computer, phone or router | the app: decides what goes through the tunnel |
| `tsubasa-tun` | the server | the server for yamabiko. Also a plain VPN client, without yamabiko's speed |
| `tsubasa-client`, `tsubasa-server` | either end | carry the UDP of one application |
| `tsubasa-middle` | a machine in between | passes traffic on to the next |

Releases with the same first two digits work together (310 to 319). Update both ends, and you have all that
the newest one can do.

## Community

Questions and talk: <https://t.me/tsubasahub>. Releases: <https://t.me/tsubasafly>. Bugs:
[issues](https://github.com/AFK-in-RL/tsubasa/issues). Security: [SECURITY.md](SECURITY.md).

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/AFK-in-RL/tsubasa/stats/stars-dark.svg">
  <img src="https://raw.githubusercontent.com/AFK-in-RL/tsubasa/stats/stars.svg" alt="tsubasa: stars and forks over time" width="100%">
</picture>

If tsubasa is useful to you, you can send USDT or USDC on Solana to
`AQ4poB1f5ur8Q2AaRPVoMwq5ZkTLGYBMy7HPe3DW3YwQ`. It is a thank-you, and buys neither support nor a licence.

## License

[PolyForm Noncommercial 1.0.0](LICENSE): the source is open to read, and free to use, change and pass on for
any noncommercial purpose. Commercial use, also inside a company, needs a licence from the author: ask in an
issue. Copies carry the licence and the notice in [NOTICE](NOTICE).

The author has published it under no other licence. A copy that says MIT, GPL or AGPL does not give those
rights. If you send a change, you agree that the author may distribute it under these and any other terms. The
libraries used keep their own licences, listed in `THIRD-PARTY-LICENSES.txt` in each release.
