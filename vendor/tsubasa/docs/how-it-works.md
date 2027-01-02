# How it works

What tsubasa and yamabiko do inside, and why. To use them you need none of this: the
[guides](../README.md#documentation) are for that. The numbers are in [Measurements](measurements.md), the
bytes on the wire in [PROTOCOL.md](../PROTOCOL.md).

- [In one picture](#in-one-picture)
- [Downloads: streams](#downloads-streams)
- [Calls, games and all other packets](#calls-games-and-all-other-packets)
- [Several routes at once](#several-routes-at-once)
- [Sessions](#sessions)
- [Looking like something else](#looking-like-something-else)
- [Going as TCP](#going-as-tcp)
- [Packet sizes](#packet-sizes)
- [Names](#names)
- [What changes on a machine](#what-changes-on-a-machine)
- [A network of one's own machines](#a-network-of-ones-own-machines)
- [Relays](#relays)
- [Updates](#updates)
- [Encryption](#encryption)
- [Using the processor well](#using-the-processor-well)
- [Building it, and what is where](#building-it-and-what-is-where)

## In one picture

```
 your programs                                                     websites
      │                                                                ▲
      ▼                                                                │
 ┌─ yamabiko ───────────────────┐        ┌─ tsubasa-tun ───────────────┴─┐
 │ rules: tunnel, direct, block │        │ opens the connections         │
 │                              │        │                               │
 │ TCP  ─▶ streams              │        │              streams ─▶ TCP   │
 │ rest ─▶ packets with repairs │        │ packets with repairs ─▶ rest  │
 │                              │        │                               │
 │ one session: keys, routes    │══UDP══▶│ one session: keys, routes     │
 └──────────────────────────────┘        └───────────────────────────────┘
```

Everything rests on one observation. On a long line that loses packets, waiting is what costs time, not
bandwidth. A lost packet that has to be asked for again arrives a whole round trip later, and until then
everything behind it waits. TCP moreover takes each loss for a sign that it is too fast, and slows down.

So tsubasa sends a little more than was asked for, and the other end works out what is missing. How much more
is decided by what the line loses at the moment.

There are two ways through the tunnel. TCP goes as **streams**, which may take all the line has. Everything
else goes as **packets**, which must not wait. Both use the same session, and the same routes.

<a id="streams"></a>
## Downloads: streams

### TCP ends at both sides

A TCP connection inside a tunnel has two layers doing the same job: the tunnel repairs what it can, and TCP
still notices losses over the whole distance and slows down for them.

yamabiko therefore ends each TCP connection on your device, and the server opens a new one to the website.
Between them the bytes travel as a stream of tsubasa's own. TCP at either end sees a short, clean line. The
request travels with the opening of the stream, so a small one takes one round trip in place of two.

### Repairs instead of sending again

What is on its way is cut into blocks of 64 to 256 packets. Behind each block go repair packets, each of them
a sum of the block's packets with random factors. Any of them stands in for any packet that was lost: a block
is complete as soon as enough packets have arrived, whichever they are.

The receiver does not ask for a packet by name. It says how many each block still lacks, and the sender sends
that many new repairs. A packet that is sent again can be lost again, and the reader would wait for the one
that is lost most often. With repairs any packet will do.

How many repairs go out ahead of any loss follows from the loss counted over the last 512 packets. A line that
turns bad, or good, is noticed within 64. The end of an answer gets more, because there a loss would cost a
round trip that nothing hides.

### How fast to send

Each end keeps an account of every route: how long a round trip takes, how long packets queue on the way out,
how fast they arrive, and how many do. One rule decides the speed from that, in the spirit of BBR:

- **Send at the rate at which packets arrive.** Every so often try a little more, and stay there if it
  arrives.
- **Loss alone is no reason to slow down.** What a line loses at any speed is made up for: so much more is
  sent. Loss that grows with the speed is a reason, and nothing is made up for then: something on the way
  drops what is too much.
- **A queue on the way out is a reason to slow down.** A queue on the way back is not; that is somebody
  else's.
- **When the round trip becomes longer**, pause for one round trip and see whether that was its own queue or a
  longer way.
- **After a pause, go at the speed at which the last burst came through.** A web page is over before a speed
  could be found for it, so each one teaches the next.
- **A line that was used before is taken up at the speed it had**, also after a restart and the next day.
- **Several senders on one line each come down by what they are all over it**, so they share it evenly.

If you know what your line carries, `max-rate` sets a limit that is never crossed.

### What goes first

Of all streams with something to send, the next packet is for the one that has sent least lately. A page that
you open beside four downloads waits behind none of them, and nobody has to say which is which.

Between two downloads that is even: each has half. If nobody waits for one of them, you can say so with a lane
that [goes last](https://github.com/AFK-in-RL/yamabiko/blob/main/docs/routing.md#what-nobody-waits-for). What
goes by it has what the others leave, and one packet in sixteen while they want all there is.

A page that goes ahead of a download has blocks of its own, so it does not wait for the download's packets to
be repaired. Where the line loses packets, a small request goes twice, by the two quickest routes.

A silence in the middle of an answer is suspicious. yamabiko asks after about a round trip, so a dead route is
noticed in a second or two.

### Browsers and HTTP/3

HTTP/3 runs over UDP, with a speed control of its own that works against the whole distance and all its loss.
So yamabiko answers a browser's first HTTP/3 packet as a server would that does not speak it. The browser
takes TCP at once, and is faster. `streams.http3 = true` lets HTTP/3 through.

### Memory

How far a sender may run ahead of a program that reads slowly is limited: 32 MB for all downloads at yamabiko,
64 MB at a server, and half of that for one stream. It follows the reader. `conn-window` raises it, for one
fast download over a long line.

The server watches how much memory its machine has left. When that runs short it takes in less; it is not
ended by the system for want of it.

<a id="error-correction"></a>
## Calls, games and all other packets

What is not TCP crosses the tunnel packet by packet, at once and in full.

### Repairs

Each repair is a sum, with random factors, of the packets that went in the last 60 ms, and stands in for any
one of them. There are no blocks here, whose end a lost packet would have to wait for.

The other end reports every 20 ms what has arrived. From that the sender works out how many repairs it takes
for at most two packets in a thousand to be more than 8 ms late. On a line that loses nothing it sends next to
none. The last packet of a burst, which in a call is every packet, gets its repairs right behind it, and one
more 25 ms later in case the line was dead for a moment.

What is still missing after 12 ms is asked for. If the packets drown in a queue or a limit, no repairs are
sent, because they would only drown more of them.

### Order

Long routes swap packets, and TCP inside a tunnel would take that for loss. The receiver puts them back into
order, and waits for a missing one 40 ms at most. A packet that turns up later is still handed on.

With `cc` the packets are also paced at the speed measured on the route. That is an experiment, and off.

## Several routes at once

### Where routes come from

Between two points there are many ways, and routers choose one by the addresses and ports of a packet. So two
connections from different ports of your device can take different ways, and these differ a lot: on one real
line half of 64 ports had a round trip under 100 ms and six had 870 ms.

A session can use up to 16 of them. They come from

- different ports of your device (`paths = 4`);
- different ports of the server, when it listens on several;
- further addresses of the server (`also=` in its link), such as IPv6 beside IPv4;
- other machines of your network that pass packets on without being able to read them.

A new session tries four ports at once and starts on the one that is answered first, so a bad draw at the
start does not stick.

### Choosing among them

Each end measures every route in the direction in which it sends, because the way there and the way back are
often different. Packets go by the routes that lose least, where one more percent of loss counts like 15 ms of
delay. A route that is not used carries a small packet now and then and is taken up again when it gets better.
One that stops answering is left within a second.

There are networks that hold a connection down once it has brought much. When all that a session uses lose
clearly more than they did, it begins another, in the place of the worst if there may be no more. If that
brings most of what comes, the others that are held down are exchanged too, one after another. If not, it was
the line, and it is longer until the next.

Streams choose anew for each packet: by which route would it be there soonest? A small request passes a
download that fills one route on another one that is empty. A download uses all routes that add speed. Whether
one does is seen from the queues: two routes whose queues grow and shrink together share a line, and using
both would gain nothing.

### Ports of the server

A server on Linux is reached at every UDP port that no program of the machine uses, and tells its clients of a
few of them. When a network blocks one port, the session goes on by another.

## Sessions

### One round trip to begin

The first packet carries the client's keys and the server's answer carries its own. After that round trip the
session has its final keys, those against quantum computers included. The first message is larger than one
packet should be, so it is sent as many small pieces of which any eight to ten are enough; loss does not delay
it.

### New connections for the same session

A session is more than a connection. It stays while the connections that carry it change:

- your device moves to another network;
- a connection is due to be replaced, after 15 minutes under a look (`hop`);
- a network cuts one.

New connections carry data from their first packet on. Open downloads and `ssh` go on.

### Devices that sleep

The server keeps the session of a device that has gone silent for a day. A laptop that wakes finds its `ssh`
where it was, and its first page takes as long as any other.

### Restarting a server

`systemctl reload tsubasa-tun` starts the new version, or the new settings, in the place of the old, in the
same process. The network adapter stays, and so do the connections to websites. The old program hands over how
far each stream had got. Downloads pause for about a third of a second.

## Looking like something else

### Obfuscation

Encrypted packets still have a header that gives them away: a session number and a counter that goes up by
one. With `obfs` the header is encrypted as well. Then nothing in a packet is fixed, and nobody without the
password can say what it is. This costs no bytes.

Under TCP headers each packet is a TLS record instead, because some networks block a TCP connection that
begins with random bytes.

<a id="the-quic-look"></a>
### Looking like a browser

With a look each connection opens as Chrome opens one to a website: over UDP with HTTP/3's handshake, under
TCP headers with TLS. The opening is copied from a capture, in its bytes, its order and its sizes. Two of its
fields are large and random in a browser too, and tsubasa's own handshake is in those.

What follows is in a browser's form as well:

- the server answers with as many packets, of such sizes, as the website itself does;
- every later packet has the form of a QUIC packet, or is a TLS record;
- a connection with nothing open in it ends after 29 seconds without a word, and one that waits for something
  speaks every 27 seconds, as Chrome does;
- when it comes back it offers the ticket it was given, and sends its request with the first packets.

yamabiko picks the website, from 29 that behave like the server does. The password and the server's address
decide which, so that one server is asked for the same few each time. Several routes ask for several websites,
as a page does.

### Strangers find a website

Somebody who tries your server to see what it is, or plays a recorded opening again, is connected through to a
website that your devices ask for, and sees its real certificate. The server learns the website from them;
there is nothing to set. If no device has a look, strangers get no answer at all.

### When a name is cut off

Some networks read the website's name and then drop everything to that address and port for three minutes. So
each opening is also a test of its name. If nothing comes through behind it, yamabiko opens another connection
within a second or two, with another name and at another port of the server, and does not use that name again
for a day.

<a id="when-every-connection-is-cut-after-a-few-packets"></a>
### When each connection is cut after a few packets

Other networks let a connection to a foreign data centre have some 25 packets and then nothing, unless it asks
for a website that they know. Each new connection has 25 again.

Both ends count how far each connection got. When the last few ended after about as many packets, the client
goes by that:

- the next connection stands ready before the current one is used up, and neither end sends into a used one;
- one more route tries the names there are, one after another, and carries nothing else;
- a connection that goes on past the limit has a name that gets through. Your traffic goes on by that very
  one, those after it use the name, and it is remembered, for each server port by itself;
- the ports of your device are taken in turn, because the network remembers a used one for three minutes.

Where another address, or TCP, is not cut, all traffic goes there. None of this happens before a connection is
cut.

The first one that is cut tells nobody: an answer stops, as it may anywhere. So until one connection has come
past 64 packets in a network, what yamabiko sends to say that it has something also asks the server for a
word. When that does not come it opens another connection beside the first, and goes on by whichever answers.

**The server begins.** Some of those networks cut only what is begun at your end. So one more thing is tried
as a name is, before the names: the client says which connection it is about to open, the server sends the
first packet of it, and the client goes on from there. Your router throws that packet away, because it knows
of no such connection; the network has seen it all the same. Then as many small packets go there at once as it
takes to come past the limit, so that one round trip says whether it does. If so, your traffic goes on by that
very connection, and those after it are begun like that. One is kept through a pause of up to three minutes,
where a browser's ends after half of one. If not, nothing was slower for it, and it is tried again after ten
minutes.

It needs a router that keeps the port a connection is opened from, as most at home do: the server does not
know another. The server can do it by the ports that it lends too, on Linux with nftables 1.0 or later.

### What it covers

The opening of each connection, and the form of every packet after it. Their sizes and times are those of your
traffic, and the address is your server's: the [threat model](../THREAT-MODEL.md#on-the-way) has what follows
from that. With a website of your own behind the server, the name leads there too. The opening is that of
Chrome 158, and it needs a path that takes packets of 1250 bytes.

<a id="when-udp-does-not-get-through"></a>
## Going as TCP

For networks that treat UDP badly, the same packets can have TCP headers in place of UDP ones ("fake-TCP"). On
the way they look like a TCP connection. They are not one: nothing is sent again and nothing waits for what
was lost.

**Both at once.** With `faketcp-auto` such a connection is one more route of the session. It is tried when UDP
loses much or stops, and when a transfer has gone on for eight seconds. The traffic stays there only if more
arrives in each of four counts of two seconds than UDP ever delivered in the last two minutes. Otherwise it
goes back, and the next try is ten minutes later.

**At the server** the system's own TCP answers everybody, like any web server. Only when a packet has come
that a client alone can have sent does tsubasa take that connection over. A stranger's connection goes to the
website.

**On the device** the system must not answer these packets itself. On Linux and macOS a filter sees to that,
and needs root; on Windows the WinDivert driver does.

## Packet sizes

<a id="packet-sizes-a-path-drops"></a>
### Sizes that a path drops

Some networks drop UDP packets whose length lies in a certain range, and let shorter and longer ones pass.
Tools that test with one size do not notice.

Each end knows how long every packet was that it sent, and learns which arrived. When none of some length
arrive, it asks the other end for test packets around it and finds the limits to the byte. From then on
packets in that range are made longer, or split in two. The extra bytes are inside the encryption. On a line
without such a filter no test packet is ever sent. [qbreak](https://github.com/AFK-in-RL/qbreak) is a separate
tool that looks for such ranges.

### A link that takes shorter packets

Mobile networks, other tunnels and some clouds take only shorter packets than usual, and drop the rest, often
without a word. Each end uses what its system and the routers say about that. If nobody says anything but long
packets never arrive while others do, it tries eight lengths and has the right one after a few round trips.

## Names

yamabiko answers the DNS questions of your programs, and so knows which site a connection is for before it is
opened. That is how rules about sites work without anybody looking into the traffic.

### New names are not waited for

Before a program connects it asks for the name, which costs a round trip through the tunnel. For a name that
was not asked for in the last hour, yamabiko answers at once with a stand-in address that is good for one
second. The program connects to it, and yamabiko sends the server the name. The server looks it up and
connects. Meanwhile the real answer arrives and is what everybody gets from then on.

Only TCP is done like this. A call or a ping waits for the real address.

### Nobody else is asked

- **Windows** asks the resolvers of all networks at once. While yamabiko runs, Windows' own resolver may not
  ask by the physical network card, so the network you are in does not learn the names.
- **macOS** gets yamabiko's resolvers in all network services.
- **Linux** is told through systemd-resolved; without it a firewall rule leads the questions into the tunnel.
- **Browsers and systems that would switch to encrypted DNS by themselves** first ask whether they may, and
  are told no.

Names that only your own network can know, like `nas.lan`, are asked there.

### An address from somebody else

A program may have its address from an encrypted DNS of its own, and that can be wrong. But the first thing it
says on a connection, in TLS or HTTP, is the name of the site. yamabiko reads it there, so your rules hold,
and looks the name up itself. If the program's address does not answer, or shows a certificate for another
site, the connection is made again to the right one, before the program has noticed anything. A server that
uses a foreign name on purpose is recognised by its certificate and left alone. What goes to an address in
your own country stays outside the tunnel, and nothing is read there unless
[your rules have it come in](https://github.com/AFK-in-RL/yamabiko/blob/main/docs/routing.md#which-rule-wins).

## What changes on a machine

Everything here is taken back when the program stops. What a crash leaves is removed by the next start.

### A server and its host's firewall

*`firewall = false` turns all of this off.*

On Linux the server has a table of its own in nftables, `tsubasa_PORT`, and does not touch the machine's own
rules.

- **Its port is let in**, and with `gateway` its clients' traffic is let through. The rule goes in front of
  the one that refuses everything else. What the machine refuses by name stays refused. firewalld is asked by
  its own command.
- **Every free UDP port leads to it.** Ports that a program has, or takes later, are left to that program.
- **Strangers are let in slowly**: 1000 packets a second from one address. The kernel knows clients by the
  answers that they got. A flood that used to stop the server now costs it little.
- **A port by which a client has gone out is open to everybody** for two hours, by UDP, with `gateway`. Two
  players or callers can then meet directly.
- **No client can go out by a port of the machine's own**, which would let it catch what is meant for the
  server ([CVE-2021-3773](https://nvd.nist.gov/vuln/detail/CVE-2021-3773)).
- **Made-up error messages about packets that never left the machine are dropped**
  ([CVE-2026-157840](https://www.openwall.com/lists/oss-security/2026/12/29/9)). This is no replacement for a
  kernel update.
- **Known flows take a shortcut** past the routing and the rules, so the server passes on 6 to 12 % more.

### Routes on your device

- What stays outside the tunnel gets routes past it, several thousand for a country. IPv6 is taken into the
  tunnel and refused there, unless the configuration says otherwise.
- **A network cannot lead your traffic around the tunnel.** One that hands out routes for that
  ([CVE-2024-3661](https://nvd.nist.gov/vuln/detail/CVE-2024-3661)) finds them covered by narrower ones within
  milliseconds.
- **Nobody on your network can reach the tunnel's address** past the tunnel
  ([CVE-2019-14899](https://nvd.nist.gov/vuln/detail/CVE-2019-14899)); on Linux and Windows.
- **Somebody who reaches this machine from outside is answered the way they came**, so a service with an open
  port works as before (Linux).

## A network of one's own machines

[Your own machines](machines.md) says how to use it. There is no central server; each machine works out
everything by itself, from what the others have signed.

### Who is in it

Each machine has a key that never leaves it. An invitation lets one new machine in: the one that invited it
signs a certificate that says what it is called and what it may do. All machines hold all certificates.

Who came first counts. A machine can change or put out only those that came after it. When one is put out,
everything it ever signed ends with it. Above all of them stands the network's key, which is shown once and
kept on no machine.

Whatever order the certificates arrive in, all machines come to the same result.

### The map

Each machine says where it can be reached, and how far its neighbours are. The others pass that on with its
signature, so all have the same map. Neighbours compare a short digest and send only what differs; at rest
nothing is sent.

### Finding each other

A machine behind a router is reached like this: both have a session by way of a third, learn from it how the
other looks from outside, and send there at the same time. That opens both routers, and from then on they talk
directly. Over IPv6 they need no third.

If all machines have moved and no server is among them, each leaves a sealed note for the other in the public
directory that BitTorrent uses, and looks for the other's. Outsiders see that an address asks, but not who or
for whom.

Where a direct way is impossible or bad, another machine passes the packets on. It cannot read them. Which way
is used is decided as among any routes, by what is measured.

### What is opened

There is no shared network of packets. A machine opens one thing on another: a port, an address behind it, or
the internet by its line. yamabiko ends the TCP connection on your side, and the other machine opens it on its
own, after checking that you may. Losses in between are repaired as in any stream.

`NAME.internal` is an address made from that machine's key, the same everywhere. What stands on a home network
behind a machine is reached at the address that it has there, by way of that machine.

What is open belongs to no session. It survives a change of network and sleep, and on a Linux server also
`systemctl reload`.

### By way of another server

A client of one server can come to it by way of another, which has the client in its file with `to = "NAME"`.
What the client sends is encrypted for the far server and passed on as it is. The one in between counts the
bytes and can throw the client out, and sees nothing else.

### Changing settings from afar

New settings and new versions are on trial for a minute. The machine starts with them, and if nobody reaches
it to say that they stay, it goes back to the old ones by itself. What a program on the machine itself can ask
is in [Managing a server from a program](server-control.md) and, for yamabiko,
[Control](https://github.com/AFK-in-RL/yamabiko/blob/main/docs/control.md).

## Relays

`tsubasa-middle` is a server on one side and a client on the other. Each part of the way has its own keys, its
own repairs and its own look. It reads what it passes on.

With `via=` in a link it does not: the client then has a session with the far server, and the relays only
carry its packets. Streams are then repaired from end to end, and all other packets on each part.

## Updates

A release is a set of archives, a list of their checksums, and the author's signature under that list. The
program has the public key in it and takes nothing that is not signed, so it does not matter who hosts or
carries a release.

The new version first proves that it starts with the present configuration, then takes the old one's place,
and stays only if it is reached within a minute.

## Encryption

- **Keys**: a fresh X25519 exchange and ML-KEM-768 for every session, so a recorded session cannot be read
  later, even with a quantum computer and the password.
- **Password**: it becomes a key through Argon2id, with 64 MB for each guess. It proves both ends to each
  other. Use a long random one.
- **Data**: AES-256-GCM, with a number in each packet, and repeated ones are dropped.

[PROTOCOL.md](../PROTOCOL.md) has every step, and the [threat model](../THREAT-MODEL.md) what this protects.

## Using the processor well

- **Many packets in one call.** A call to the system for each packet was more than half of the work. So up to
  64 KB go down at once, and the system or the network card cuts them up. Where a card gets this wrong it is
  noticed and turned off.
- **Vector instructions.** Repairs are arithmetic on many bytes at a time. There is a version for AVX-512,
  AVX2, GFNI, SSSE3 and NEON, and Apple's matrix unit is used where it is faster. All give the same bytes.
  Encryption uses the wide AES instructions of newer processors.
- **Fetching ahead.** Much of the rest is waiting for memory, so what is needed next is fetched early.
- **Nothing polls.** What waits for something is woken by it.

`-version` says which versions are in use.

## Building it, and what is where

Go 1.27.5 or later, and nothing else to install:

```sh
go build ./cmd/...
```

`deploy/build-release.sh VERSION` makes the archives of a release, with the same bytes each time. With
`-tags purego` the programs are built without their assembly.

| package | |
|---|---|
| `internal/stream` | streams: blocks, repairs, speed, windows |
| `link` | one session: sealing, repairs for packets, reports, what the ends tell each other |
| `relay` | the programs' core: client, server, relay, routes, sessions that change |
| `internal/cc` | the account of each route, and the speed |
| `internal/fec` | the arithmetic of repairs, for each kind of processor |
| `crypto`, `internal/vaes` | the handshake and keys; AES |
| `internal/obfs`, `internal/mimic` | obfuscation; the looks |
| `internal/faketcp` | TCP headers, on Linux, macOS and Windows |
| `sizing`, `internal/calib` | packet sizes that a path drops |
| `mesh`, `internal/dht` | a network of one's own machines; finding each other |
| `netcfg`, `tun` | routes, DNS, firewall; the network adapter |
| `anew`, `internal/update` | starting anew in place; updates |
| `internal/reorder`, `internal/frame` | putting packets back into order; what is inside a packet |
| `conf`, `subscribe` | the configuration file; `tsubasa://` links |

A few small programs in `cmd/` are for measuring: `lossprobe`, `livetest`, `blobserve` and `faketcp-probe`.
