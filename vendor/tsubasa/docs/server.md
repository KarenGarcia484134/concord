# Running a server

`tsubasa-tun` on a Linux machine is the server for [yamabiko](https://github.com/AFK-in-RL/yamabiko). The
[README](../README.md#get-started) starts one with a single command. This page is for a server that stays:
started with the machine, shared with others, kept up to date.

- [Set it up as a service](#set-it-up-as-a-service)
- [A password for each person](#a-password-for-each-person)
- [Updating](#updating)
- [Ports and firewalls](#ports-and-firewalls)
- [Which machine to take](#which-machine-to-take)
- [Speed](#speed)
- [IPv6](#ipv6)
- [Devices that reach each other](#devices-that-reach-each-other)
- [Managing it from a program](#managing-it-from-a-program)

## Set it up as a service

As root, in the folder that the [release](https://github.com/AFK-in-RL/tsubasa/releases/latest) unpacks to:

```sh
install -m755 tsubasa-tun /usr/local/bin/
install -d /etc/tsubasa
install -m600 deploy/exit.toml.example /etc/tsubasa/exit.toml
sed -i "s|^# password = .*|password = \"$(openssl rand -hex 24)\"|" /etc/tsubasa/exit.toml
echo 'TSUBASA_FLAGS=-config /etc/tsubasa/exit.toml' > /etc/tsubasa/tun.env
install -m644 deploy/systemd/tsubasa-tun.service /etc/systemd/system/
systemctl enable --now tsubasa-tun
```

Then print the link that goes into yamabiko, with the address at which your server is reached:

```sh
tsubasa-tun -config /etc/tsubasa/exit.toml -link 203.0.113.5
```

The settings are in `/etc/tsubasa/exit.toml`: every one there is, each with a line on what it does. After a
change:

```sh
tsubasa-tun -config /etc/tsubasa/exit.toml -check && systemctl reload tsubasa-tun
```

Open connections go on through a reload. The log is `journalctl -u tsubasa-tun`.

What the server changes on the machine (routes, forwarding, firewall rules) it takes back when it stops.

## A password for each person

With one password everybody is the same to the server. For more than your own devices, list them in a file and
name it in `exit.toml` (`peers = "/etc/tsubasa/peers.toml"`):

```toml
[laptop]
password = "one long random secret"
ips = ["10.9.0.2"]

[anna]
password = "another long random secret"
ips = ["10.9.0.3"]
```

`-link` now prints a link for each. To add, change or remove somebody, edit the file and reload the service:
nobody else notices. There may be 64 of them. [`peers.toml.example`](../deploy/peers.toml.example) shows what
else can be said there.

## Updating

```sh
tsubasa-tun -update && systemctl reload tsubasa-tun
```

This takes the newest release, checks the author's signature, and goes on in the new version. Downloads pause
for a fraction of a second. If the server is one of [your own machines](machines.md), yamabiko's panel does
the same at a click.

A server that cannot reach GitHub can borrow your computer's connection for the length of the command:

```sh
ssh -R 1080 root@SERVER "HTTPS_PROXY=socks5://127.0.0.1:1080 tsubasa-tun -update && systemctl reload tsubasa-tun"
```

The systemd unit is not updated with the program. Copy it again when the changelog says so.

## Ports and firewalls

The server listens on UDP port 15300; `listen` changes that.

- **The provider's firewall** is yours to open, for UDP, and for TCP too if you set `transport = "auto"`.
- **The machine's own firewall** needs nothing. The server adds the rules it needs, also with ufw and
  firewalld, says in its log which, and removes them when it stops. `firewall = false` leaves the firewall
  alone; then open the port yourself.
- **Every other free UDP port leads to the server as well**, so a device whose port is blocked goes on by
  another one. Ports that a program uses stay with that program. This is a rule in the firewall too, and needs
  `nft`.
- **Port 443** is what browsers use, and the best choice with a [browser's look](difficult-networks.md):
  `listen = ":443"`.

## Small machines in front of a server

A server at the far end of a private line often has no address of its own on the internet. A small machine in
front of the line hands a port on to it, and that is where your devices connect. The cheap ones are fast for a
while and are then held to a few megabits, in the evening above all. Take several, and use them all at once:

1. **On each, hand a UDP port on to the server.** Nothing of tsubasa runs there, and they cannot read what
   passes. With the server at `10.0.0.2`:

   ```bash
   sysctl -w net.ipv4.ip_forward=1
   iptables -t nat -A PREROUTING -p udp --dport 15300 -j DNAT --to-destination 10.0.0.2:15300
   iptables -t nat -A POSTROUTING -p udp -d 10.0.0.2 --dport 15300 -j MASQUERADE
   ```

   That is gone after a restart, unless your system keeps its firewall's rules.
2. **In yamabiko add the server once for each of them**: the same password, the small machine's address, and a
   name of its own.
3. **Make a lane of them**, shared by connection, and let everything go by it:

   ```toml
   active = "front"

   [lanes]
   front = ["by:connection", "front1", "front2", "front3"]
   ```

   In the panel: Settings, Routing, and then "All else" on the front page.

Each connection goes by the one through which it is done first. One that is held back gets few, and one that
is silent none. Websites see the server's address whichever it was, so you stay logged in. A single connection
goes by one of them, so a download has all of them together if its program opens several. Leave `paths` at 1.

## Which machine to take

Any Linux machine or VPS on which you are root. Two things matter most: a good connection to where you are,
and the processor, if you want hundreds of megabits.

Encryption and repairs are quick on processors that have AVX-512, GFNI and VAES: Intel since Ice Lake (2021),
AMD since Zen 4 (2022). What it takes to send 1 GB, in seconds of one core:

| | nothing lost | 5 % lost | 20 % lost |
|---|---|---|---|
| Xeon 8457C (2023) | 2.3 | 5.7 | 10.9 |
| Xeon Gold 6330 (2021) | 2.4 | 5.5 | 10.4 |
| EPYC, third generation (2021) | 3.3 | 8.7 | 17.4 |
| Xeon E5-2690 v4 (2016) | 6.2 | 13.9 | 34.1 |
| Xeon Platinum (2017), often the cheapest kind | 13.2 | 21.9 | 35.2 |

`tsubasa-tun -version` ends in `fec gfni512` where all of it is in use.

Some machines need a closer look:

- **A container, or a VPS that is one**, needs `/dev/net/tun` and the right to change the network
  (`CAP_NET_ADMIN`). Hosting panels call the first TUN/TAP.
- **Behind NAT with a few forwarded ports**: listen on one that is forwarded for UDP.
- **IPv6 only**: devices with IPv6 reach it, but it reaches nothing that has IPv4 alone, and that is much of
  the internet.
- **FreeBSD** works as a server too. Windows and macOS do not send traffic on to the internet.

## Speed

Most of it needs no setting. These are for special cases:

| setting | when |
|---|---|
| `max-rate = "100M"` | your provider sells the port at this speed and drops what is above it |
| `listen = ":15300-15307"` | the line loses a lot: eight ports give each device more routes to choose from |

In a container, let UDP sockets hold more, on the host: `sysctl -w net.core.rmem_max=8388608`. If it is slow
for no such reason, see [Troubleshooting](troubleshooting.md#it-is-slow).

## IPv6

Give the tunnel an IPv6 network beside the IPv4 one, and the server sends it on to the internet:

```toml
tun-addr = "10.9.0.1/24,fd09::1/64"
```

A device then has `tun-addr = "10.9.0.2/24,fd09::2/64"`, and `ipv6 = "tunnel"` under `[route]`.

## Devices that reach each other

For your own machines, [make them one network](machines.md): they find each other by name, directly where
possible.

Without that, the devices of one server can reach each other through it at their tunnel addresses:
`client-to-client = true` in `exit.toml`, and `let-in = true` in the yamabiko that is to be reached. It is all
or nothing: there are no rules for who may reach whom.

## Managing it from a program

With `control = "unix:/run/tsubasa-tun.sock"` the server answers HTTP on that socket file: who is connected
and how much each has used, adding and removing people, settings, updates.
[Managing a server from a program](server-control.md) has all of it.

```sh
curl --unix-socket /run/tsubasa-tun.sock http://localhost/v1/users
```
