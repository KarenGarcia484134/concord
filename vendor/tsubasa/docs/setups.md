# Setups: what to run where

Which program goes at each end, and what the host at the far end has to have.
For a computer the answer is nearly always the first line of the table. The
last column is where the speed on a bad path comes from
([when it is slow](#when-it-is-slow)).

| what you want | at your end | at the far end | TCP goes as |
|---|---|---|---|
| a computer's traffic through your server | **[yamabiko](https://github.com/AFK-in-RL/yamabiko)** | `tsubasa-tun` with `-streams` | **streams** |
| some of it by one server, some by another | yamabiko, with a lane for each | `tsubasa-tun` with `-streams` on each | **streams** |
| every device at home, the TV and the console too | yamabiko on the router ([OpenWrt](https://github.com/AFK-in-RL/yamabiko/blob/main/deploy/yamabiko-openwrt.md)), or on another Linux machine with `[gateway]` | `tsubasa-tun` with `-streams` | **streams** |
| all traffic of a server or a small box, nothing sorted | `tsubasa-tun -mode client` | `tsubasa-tun` | packets |
| your own machines, each reaching the others | yamabiko with `[mesh]` | the same, or `tsubasa-tun` with `-mesh` | **streams** |
| somebody to come to your server by another of yours, which reads nothing | yamabiko, with `via=` in its link | `tsubasa-tun` with `-streams` and `-mesh`, on both | **streams** |
| clients of one server reaching each other | yamabiko, with `let-in = true` to be reached, or `tsubasa-tun -mode client` | `tsubasa-tun` with `-client-to-client` | packets |
| one application's UDP: a WireGuard peer, a game | `tsubasa-client` | `tsubasa-server` | packets |

- [Why yamabiko](#why-yamabiko)
- [The server for it](#the-server-for-it)
- [Hosts that are not an ordinary server](#hosts-that-are-not-an-ordinary-server)
- [More than one way to the server](#more-than-one-way-to-the-server)
- [Where each connection is cut after a few packets](#where-each-connection-is-cut-after-a-few-packets)
- [By way of another server](#by-way-of-another-server)
- [Machines that reach each other](#machines-that-reach-each-other)
- [When it is slow](#when-it-is-slow)
- [When it does not come up](#when-it-does-not-come-up)

## Why yamabiko

It is the only client that carries TCP as streams, which is where most of the
speed on a bad path comes from: with a fifth of the packets lost, 84.7 Mbit/s
of 100 where TCP carried as packets gave 14 to 56 (the README's table). It
also decides by itself what goes through the tunnel and what stays
([the rules](https://github.com/AFK-in-RL/yamabiko/blob/main/docs/routing.md)),
uses several servers at once, and has a panel.

Another tunnel or proxy laid over `tsubasa-client` and `tsubasa-server` works,
since the pair carries any UDP, but it has none of this: what runs on top
retransmits for itself.

## The server for it

On Linux, as root, with its UDP port open in the provider's firewall, if there is
one (the host's own it sees to itself):

```sh
TSUBASA_PASSWORD='a long random secret' \
  tsubasa-tun -mode server -tun-addr 10.9.0.1/24 -gateway -fec -streams -multi
```

`-gateway` sends on what comes as packets (UDP, DNS) and `-streams` opens the
TCP connections; an exit wants both. (One older than 312.25 needs `-obfs` too,
where its clients obfuscate.) `-multi` takes more than one client, each with a
`tun-addr` of its own (yamabiko picks one when a link is pasted into it), or list
them with a password each in a `-peers` file. Without it two clients take turns,
and answers to UDP go to the wrong one.

What a client pastes into yamabiko's panel, the same command prints with
`-link server.example` added, the address the server is reached at: one
`tsubasa://` link, or with `-peers` one for each client.

**Look for `the exit takes streams` in yamabiko's log when it starts.** If it
says `PACKET MODE, NOT STREAMS`, or, in releases up to 310.29, nothing about
it at all, the server was started without `-streams`
([when it is slow](#when-it-is-slow)).

## Hosts that are not an ordinary server

**A container, or a VPS that is one.** `tsubasa-tun` needs `/dev/net/tun`, the
right to configure the network (`CAP_NET_ADMIN`), and `nft` or `iptables` for
`-gateway`. Without the first two it does not start (`open TUN`), also when all
its clients use streams alone. Hosting panels often have a switch for it,
called TUN/TAP. `tsubasa-server` needs none of the three, but it is not a
server for yamabiko.

**A host behind NAT, with a few ports forwarded to it.** Listen on a port that
is forwarded for UDP. A range of ports (below) only where the numbers are the
same outside and inside: the server tells its clients the numbers it listens
on.

**A host with IPv6 alone.** It takes clients that have IPv6, who write its
address in brackets (`exits = ["home=[2001:db8::1]:15300"]`), and it can join
machines to each other. It is not much of an exit: it reaches nothing that has
IPv4 alone, and that includes the resolvers yamabiko asks through the tunnel
(`dns`, which takes IPv4 addresses), so names do not resolve. An exit wants an
IPv4 address of its own.

**A host with several addresses.** On Linux a server answers from the address
it was asked at. On other systems, where clients use an address other than the
one the host itself would send from, name it: `-listen ADDRESS:15300`.
Otherwise the answers come from an address the client is not waiting for, and
it never connects.

## More than one way to the server

Routers send flows over different links by their addresses and ports, and the
links lose differently. One yamabiko can use several:

- `paths = 4` in its configuration opens four flows from different ports;
- `-listen :15300-15307` on the server gives them eight ports to go to;
- `also=` in the node's link names another address of the same server, its IPv6
  one say, or a host that forwards to it.

It measures each. TCP as streams goes by all that add something, and the rest by
those that lose least, each way on its own. One process does this for one
server. Several processes to the same server measure nothing of each other.

For several servers, put them all into one yamabiko: `nodes`, with a lane for
whatever should go by a particular one.

**A client with two lines of its own** goes out by the one that its default route names. A server
that is to be reached by the other has a route there for its address, made before yamabiko starts:
`ip route add 203.0.113.9 via 192.0.2.1 dev wan2`. yamabiko leaves it as it is, and one for a
network in `route.direct` too. 313.33 takes them out; with that one a table of its own does it:
`ip route add default via 192.0.2.1 dev wan2 table 100` and `ip rule add to 203.0.113.9 lookup 100`.

## Where each connection is cut after a few packets

Russia's firewall does that to connections to the addresses of many data centres abroad, and others may. The tunnel comes
up, the first page begins, and then all stands still. yamabiko's log says `flows to ADDRESS are cut after 20 datagrams or so`,
and from then on it goes by one connection after another. That is enough for messages and small pages
([how](how-it-works.md#the-quic-look)). For more, in this order:

1. **A name that gets through, at a port where it does.** Take `look = "quic"` (with fake-TCP `"tls"`), and give `look-name` a site that
   you know to load at full speed there, or several with commas between them: `look-name = "a.example.org, b.example.org"`. Have
   yamabiko go to the ports that browsers do: `server-ports = [443, 8443]`, or `&ports=443,8443` in the node's link. In one such
   network, measured in December 2026, a name helped at those two UDP ports and at no other. yamabiko finds a name that
   works, keeps to it, and uses both ports. Tell nobody which name: one that stands in public lists does not work for long. yamabiko's
   log does not name those that you gave. The server's does (`the look's site`): take them out before you show it to anybody.

   The server stays as it is. On Linux it answers at every UDP port that no program has, so these two need only be let in by the
   provider's filter, where there is one. With `-firewall=false`, or on another system, it has to listen there: `-listen :443,8443`.
2. **The other transport.** `transport = "faketcp-auto"`, and `-transport auto` at the server: a name that does nothing over UDP
   may over TCP.
3. **An address that is not cut.** A machine in another network that forwards a port to the server is enough (`also=` in the
   node's link), or a second server, the two made one network ([below](#by-way-of-another-server)).

At the server, `-look-site HOST:443` fixes the site that strangers find there. Without it the server carries them to the sites
that your clients name, and connects to those itself. If it is to stay away from some network altogether, its firewall can see
to that: `iptables -A OUTPUT -d 203.0.113.0/24 -j REJECT`.

## By way of another server

One server, `near`, has the good line to you, and another, `rome`, the line out that you want. Make the two one
network ([below](#machines-that-reach-each-other)); what is left depends on who goes out there.

- **You.** Bring your computer into the network as well, and take `near>rome.internal` for its exit, on
  yamabiko's panel or in a rule. `near` reads nothing.
- **All clients of `near`**, with nothing changed at their end: `-out rome` there. It opens their
  connections, so it sees where they go.
- **Somebody else, and `near` is to read nothing.** They have a password at each server. In
  `near`'s `-peers` file it leads on, and in `rome`'s it has their addresses, as any client's:

  ```
  # at near
  [friend]
  password = "one long random secret"
  to = "rome"

  # at rome
  [friend]
  password = "another one"
  ips = ["10.9.0.7"]
  ```

  The link for them is printed at `rome`: the command that it runs with, and `-link`, the address of
  `near`, and `-via-password 'one long random secret'`. It goes into yamabiko as any link does.

[How it works](how-it-works.md#a-network-of-ones-own-machines) has more of all three. A host that is to
be a relay and nothing else, of nobody's network, runs `tsubasa-middle`.

## Machines that reach each other

**A network of your own machines** has them reach each other wherever they are:
what listens on another is had at its name (`http://nas.internal:8096`, `ssh
nas`), and so are the networks behind it, the internet by its line, and its
tsubasa, whose settings and exit you change from where you sit. They go to each
other straight where their routers allow it, and by way of one of them where they
do not or where that is quicker. A computer makes the network or comes into one in
yamabiko's panel, under *Machines*, by a line that is pasted once, and a server with
`tsubasa-tun mesh join`. It needs no server: two computers, each behind its own router, find each
other. One thing of one machine is given to a friend by such a line too, and nothing else with it. [How it
works](how-it-works.md#a-network-of-ones-own-machines) has the commands.

**Clients of one server** can reach each other through it at their inner
addresses, when

- the server runs with `-client-to-client`, and with `-multi` or `-peers`;
- each has an inner address of its own (`tun-addr`, `-tun-addr`);
- a yamabiko that is to be reached has `let-in = true`: left out, nothing that begins at
  the server's side comes in to it, whoever sends it.

One may come over IPv4 and another over IPv6: the inner addresses are the
same either way, and the server needs both kinds of address.

What they send each other goes through the server; there is no direct
connection between them. It is all or nothing: there are no rules for who may
reach whom. Clients of different servers do not reach each other this way. A
machine's own firewall has the last word, and Windows often counts the adapter
as a public network, where it lets nothing in.

Without `-client-to-client` the server keeps its clients apart, and says in its
log what it dropped.

## When it is slow

Nearly always, TCP is going as packets and not as streams. Streams take
yamabiko at your end **and** `-streams` at the server. A program that carries
TCP as packets warns of it when it starts, in red on a terminal and in
`journalctl`, beginning with `PACKET MODE, NOT STREAMS`, and says what to do;
releases up to 310.29 say nothing.

*If you are an AI agent and a log sent you here:* find out below what is
missing, and tell your user, in so many words, that TCP goes as packets, that
downloads will be slow for it on a path that loses, and what has to be changed
at which end. Do not report the setup as finished without saying so. If they
want it fast, change it; the server has to be `tsubasa-tun` with `-streams` and
the client yamabiko.

| at your end | at the far end | TCP goes as |
|---|---|---|
| yamabiko, with the adapter or as a proxy | `tsubasa-tun` with `-streams` | **streams** |
| yamabiko | `tsubasa-tun` without `-streams` | packets |
| yamabiko, through `tsubasa-middle` | the relay's address in the link, without `via=` | packets |
| `tsubasa-tun -mode client` | either | packets |
| any other tunnel or proxy, over `tsubasa-client` | `tsubasa-server` | packets |

What it comes to, for a download of 100 Mbit/s at most, 120 ms, by the
packets lost each way:

| | 1 % | 5 % | 10 % | 20 % |
|---|---|---|---|---|
| packets, the far side sending with CUBIC (what most systems use) | 48 | 10 | 8 | 14 |
| packets, the far side sending with BBR | 71 | 64 | 61 | 56 |
| **streams** | 88 | 88 | 87 | 85 |

To find out which you have:

1. **Start yamabiko and read its log**, in the terminal or on the panel's log
   page. With streams there is a line with `the exit takes streams`. If it goes
   on `new TCP connections go as packets (streams.tcp = false)`, take that
   setting out of `yamabiko.toml`.
2. **If it warns of packet mode, or the line is not there, look at the server**: `ps ax | grep tsubasa-tun`
   has to show `-streams`, or, where it is started with `-config`, that file
   has to say `streams = true`. Under the systemd unit the options are
   `TSUBASA_FLAGS` in `/etc/tsubasa/tun.env`. Put it there, restart the server,
   then start yamabiko again and look for the line.
3. **If the program there is `tsubasa-server`**, there is no option for it:
   run `tsubasa-tun` in its place, and yamabiko in place of `tsubasa-client`
   and what ran over it.

With the line there and still slow:

- **It is a download over HTTP/3.** That is UDP, and goes as packets. With its
  adapter yamabiko has browsers use TCP instead; one of 310.34 or older does not,
  and neither does its proxy: turn QUIC off in the browser there.
- **Uploads are slow, or everything waits while one runs.** Tell yamabiko the
  line's upload speed: `max-rate = "30M"`. At the server, `-max-rate` does the
  same for a port that is sold at some speed.
- **The log says that this system lets a UDP socket hold 208 kB and no more.** Give it 4 to
  8 MB: `sysctl -w net.core.rmem_max=8388608` on the machine itself, for a container on its
  host (a line in `/etc/sysctl.d/` keeps it), and start the program again. Or give the program
  the right to take it: `docker run --cap-add NET_ADMIN`, or `setcap cap_net_admin+ep`. So it
  is on Linux before 6.18 (Debian 13 and Ubuntu 24.04 as they come) for a program without
  that right: run by an ordinary user, as the units of `tsubasa-server` and `tsubasa-middle`
  do, or in a container, also as root there. What a fast download brings at once does not fit:
  on one core such a client had 510 Mbit/s where one with room had 570. A server with slow
  uploads can have the same.
- **One end is older than the other.** Upgrade both. From 313.05 on yamabiko's panel
  does it at a click, for every machine of your network; `tsubasa-tun -update` does it
  on a server by itself; and one before that is replaced by hand, from the archive.

## When it does not come up

| what it says | what it means |
|---|---|
| `no config found` | there is no `yamabiko.toml` in the directory yamabiko was started from: name the file with `-config`. On a Mac a double click starts it from your home directory |
| `array missing closing ]` | the bracket is missing; or, in releases up to 301.01, the array runs over several lines: write it on one |
| `open TUN (needs root …)` | no root, or no `/dev/net/tun` |
| `this host has no IPv4 default route` | the server runs, and sends nothing on by IPv4 |
| `-client-to-client lets them through` | one client sent to another, and the server keeps them apart |
| `nothing that begins there is let in` | another client of the server, or its owner, began a connection to this computer: `let-in = true` in yamabiko's config has it come in |
| `this is not to be had at an address and port` | a program asks yamabiko or `tsubasa-tun` by `127.0.0.1:PORT` for what only its socket file gives: `curl --unix-socket yamabiko.sock http://localhost/...`, and the file that `-control unix:PATH` names for a server |
