# Measurements

The numbers behind what the other pages say, how each was measured, and with which version.

- [How](#how)
- [Downloads, beside WireGuard](#downloads-beside-wireguard)
- [What it costs in bytes](#what-it-costs-in-bytes)
- [Calls and games](#calls-and-games)
- [Web pages](#web-pages)
- [Several routes](#several-routes)
- [Going as TCP](#going-as-tcp)
- [Networks that cut](#networks-that-cut)
- [Links that take shorter packets](#links-that-take-shorter-packets)
- [The server](#the-server)
- [Your own machines](#your-own-machines)
- [The score in the panel](#the-score-in-the-panel)

## How

Most numbers come from lines made on one Linux machine: two network namespaces with a third between them,
whose interfaces delay, lose and limit what passes (`netem`). Such a line can be set up again exactly, and
nothing else is on it. The loss is random and the same in both directions. Where a real line was used, it says
so.

Compared programs took turns, so that both had the same line and the same machine at the same time.

If you measure something yourself, [tell us](https://github.com/AFK-in-RL/tsubasa/issues): what you ran, on
what, and what came out.

## Downloads, beside WireGuard

One download of 15 seconds, in Mbit/s. WireGuard is the Linux kernel's, with each of the two kinds of TCP that
servers commonly use.

**1 Gbit/s, 120 ms round trip.** Mean of three rounds. EPYC of the third generation with 8 threads, 313.43.
TCP had buffers of 64 MB.

| lost, each way | WireGuard, cubic | WireGuard, BBR | tsubasa |
|---|---|---|---|
| none | 633 | 504 | **895** |
| 1 % | 1.3 | 407 | **721** |
| 5 % | 0.5 | 278 | **651** |
| 10 % | 0.3 | 111 | **587** |

BBR varied most at 10 %: 15, 199 and 118 in the three rounds. tsubasa had 593, 587 and 582.

**100 Mbit/s, 120 ms round trip.** Mean of two rounds, the same machine and version. The last column is
`tsubasa-tun` as a client, without yamabiko, so TCP goes packet by packet.

| lost, each way | WireGuard, cubic | WireGuard, BBR | tsubasa | `tsubasa-tun` alone, cubic |
|---|---|---|---|---|
| none | 85.9 | 79.9 | **92.2** | 84.2 |
| 1 % | 2.0 | 63.8 | **91.0** | 76.3 |
| 5 % | 0.4 | 47.8 | **88.0** | 72.4 |
| 10 % | 0.2 | 25.1 | **85.9** | 71.4 |
| 20 % | 0.1 | 7.2 | **80.8** | 70.6 |
| 30 % | 0.1 | 0.5 | **76.2** | 67.3 |

**A small answer of 64 KB** on that line, median of five, in milliseconds:

| lost, each way | WireGuard, cubic | WireGuard, BBR | tsubasa |
|---|---|---|---|
| none | 485 | 548 | **128** |
| 5 % | 725 | 661 | **128** |
| 10 % | 1027 | 853 | **129** |
| 20 % | 3120 | 1640 | **133** |

**On a real line** of 230 ms that lost 7 to 17 % of its pings, by turns: yamabiko 122 Mbit/s (15 runs),
WireGuard with BBR 42 (10 runs), with cubic 0.3. A 64 KB answer took 0.31 s and 1.42 s. (310.29; WireGuard was
`wireguard-go`.)

**Try it on your machine**, as root, with WireGuard installed:

```sh
RATE=1000 tools/lossbench/lossbench.sh ./tsubasa-tun ./yamabiko
```

## What it costs in bytes

Bytes on the wire for each byte delivered, headers included. The same runs as above.

| lost, each way | WireGuard (BBR), a download | tsubasa, a download | WireGuard, a thin stream | tsubasa, a thin stream |
|---|---|---|---|---|
| none | 1.10 | 1.04 | 1.20 | 1.23 |
| 1 % | 1.12 | 1.07 | 1.20 | 1.84 |
| 5 % | 1.16 | 1.14 | 1.20 | 2.45 |
| 10 % | 1.27 | 1.23 | 1.20 | 3.05 |
| 20 % | 1.39 | 1.44 | 1.20 | 3.69 |
| 30 % | 1.66 | 1.73 | 1.20 | 4.87 |

A download costs about what it does with WireGuard, because what WireGuard loses TCP sends again. A thin
stream (200 packets of 500 bytes a second, like a call) costs more: each packet has repairs of its own, so
that none has to wait. In turn WireGuard lost 1.0, 4.8, 9.6, 21 and 31 % of it, and tsubasa none.

## Calls and games

How late the slowest packet of 100, and of 1000, came, in milliseconds, on lines of 60 ms round trip (313.05):

| the line | slowest of 100 | slowest of 1000 |
|---|---|---|
| 20 Mbit/s, 1 % lost | 2 | 6 |
| 100 Mbit/s, 1 % lost | 0.5 | 1 |
| 5 Mbit/s, 10 % lost | 5 | 11 |
| 50 Mbit/s, 10 % lost | 2 | 3 |
| 50 Mbit/s, 30 % lost | 2 | 5 |
| 20 Mbit/s, half lost | 5 | 10 |
| 20 Mbit/s as a film's frames, 10 % lost | 3 | 17 |
| 20 Mbit/s, everything lost for 20 ms at a time, 5 % of the time | 14 | 26 |

**A download over QUIC**, whose own speed control sees what loss is left, on 200 Mbit/s and 60 ms: 181 Mbit/s
with nothing lost, 165 with 2 %, 154 with 10 %, 161 with 20 % (313.05).

## Web pages

**The first page of a new site.** 100 KB over HTTPS, 100 ms round trip, each name asked for the first time,
median of 40 (313.43):

| lost, each way | waiting for the name | answered at once | a name asked for before |
|---|---|---|---|
| none | 318 ms | **218 ms** | 216 ms |
| 5 % | 321 ms | **219 ms** | 219 ms |
| 20 % | 325 ms | **225 ms** | 222 ms |

On a real line of 130 ms the front pages of 40 sites began 126 ms sooner (±8).

**HTTP/3, or TCP as streams.** Chrome on a real line of 100 to 200 ms, two sites, six rounds by turns, median
(312.25):

| | HTTP/3, as packets | TCP, as streams |
|---|---|---|
| 100 KB, less the round trip | 56 and 132 ms | **18 and 80 ms** |
| a download of 25 MB | 65 Mbit/s | **112 Mbit/s** |

Pages of eight sites, opened by a browser that knew them, were there a fifth sooner with HTTP/3 turned down
(seven rounds, p = 0.016).

**The first answer on a line that was used before** (simulated, 314.67):

| the line | 100 KB: new, known | 1 MB: new, known |
|---|---|---|
| 1000 Mbit/s, 150 ms | 309 → 173 ms | 752 → 166 ms |
| 300 Mbit/s, 60 ms, 5 % lost | 175 → 101 ms | 343 → 115 ms |
| 80 Mbit/s, 70 ms, 16 % lost in spells | 370 → 180 ms | 768 → 313 ms |

**Uploading and downloading at once.** A small answer beside both, on 300 and 20 Mbit/s with 30 ms: 35 ms,
with 283 and 18 Mbit/s for the two transfers (313.33).

## Several routes

**Routes differ.** Sixteen ports of one computer at the same moment, on two real lines: they lost 9 to 17 % on
one and 12 to 33 % on the other, with round trips from 53 to 102 ms.

**One route or eight**, on that second line, 200 packets a second, by turns (1.0.0-rc.1):

| | lost | median round trip | bytes for each byte |
|---|---|---|---|
| one route | 21.3 % | 123 ms | 1.20 |
| eight routes | 1.6 % | 56 ms | 1.34 |
| one route, with repairs | 0.067 % | 91 ms | 1.47 |
| eight routes, with repairs | 0.033 % | 56 ms | 1.61 |

Routes change with the hour: 45 minutes later one route lost 7.2 % and four lost 3.4 %.

**Two addresses of the server**, one route to each: a download, and a small request four times a second beside
it (312.25):

| the two lines | one in use: download, request | both: download, request |
|---|---|---|
| 100 and 100 Mbit/s, 60 ms | 92 Mbit/s, 63 ms | **185 Mbit/s, 62 ms** |
| 100 and 20 Mbit/s, 60 ms | 92, 63 | **111, 63** |
| 100 and 100 Mbit/s, 60 and 120 ms | 92, 63 | **183, 62** |
| 100 and 100 Mbit/s, 120 ms, 15 % lost | 91, 125 | **175, 127** |
| both over one line of 100 Mbit/s | 92, 63 | 92, 63 |

On a real line in the evening, ten rounds by turns, a download went from 170 to 303 Mbit/s with four routes (p
= 0.017), and requests beside it from 390 to 276 ms (p = 0.011).

## Going as TCP

**As fast as UDP.** Downloads on a real line to a virtual machine with two weak cores: 881 and 923 Mbit/s as
TCP with a look, 836 and 840 over UDP (312.25).

**UDP and TCP with `faketcp-auto`**, one download of a minute, 60 ms (312.25; the last two 313.05):

| the line | what the download did, in Mbit/s |
|---|---|
| UDP held to 5, TCP to 40 | 1 to 3; from the eighth second on 26 to 32 |
| UDP loses 5 %, TCP held to 5 | 20; four seconds of trial; 21 on UDP |
| UDP stopped for 12 seconds | 32; nothing for two seconds; 32 as TCP; back on UDP without a stop |
| UDP held to 200, TCP to 600 | 195; from the twelfth second on 581 |
| UDP down to 20 after a minute, TCP at 300 | 283; ten seconds at 20; 279 as TCP |

## Networks that cut

**A website's name is cut off** for three minutes, 60 ms round trip, ten requests a second (313.33):

| the name is cut off | before | now |
|---|---|---|
| from the start: the first answer | 180.7 s | **1.9 s** |
| after a pause: the longest request | 181 s | **0.6 to 1.0 s** |

**Each connection is cut after 25 packets**, no name gets through, 399 requests in 40 s (313.90):

| | 313.71 answers | 313.90 answers |
|---|---|---|
| UDP, one route | 0 | **399, in 155 ms** |
| UDP, four routes | 24 | **399, in 155 ms** |
| as TCP | 4 | **399, in 155 ms** |

155 ms is what a request takes with nothing in between. A download on such a line has about 1 Mbit/s until a
name gets through.

**Only what your end begins is cut after 25 packets**, and the server begins the connections (314.67). No name
gets through; a page comes from right behind the server:

| 60 ms | 314.03 | 314.67 | nothing is cut |
|---|---|---|---|
| the first page of all, 200 kB | 3 to 30 s | **1.0 to 1.1 s** | 0.43 s |
| the next | 1.5 s | **0.43 s** | 0.43 s |
| a page of 60 kB from then on | 546 ms | **322 ms** | 323 ms |
| the same after a pause of 45 s | 550 ms | **323 ms** | 323 ms |
| a download, Mbit/s | 1.1 | **338** | 338 |

| 200 ms | 314.03 | 314.67 | nothing is cut |
|---|---|---|---|
| the first page of all, 200 kB | 9.5 to 10.4 s | **3.5 to 3.8 s** | 1.43 s |
| the next | 2.6 to 5.0 s | **1.43 s** | 1.43 s |
| a page of 60 kB from then on | 1.4 to 1.8 s | **1.07 s** | 1.07 s |
| the same after a pause of 45 s | 1.8 to 2.0 s | **1.07 s** | 1.07 s |
| a download, Mbit/s | 0.9 | **73** | 73 |

Where all connections are cut, whoever begins them, both versions do the same: 1.2 Mbit/s and as many answers.

From a line at home, by its router, to a server 200 ms away, in the evening, by turns with that rule in front
of the server and without it, seven new sessions of each: downloads of 32 Mbit/s on average with it and 32
without; and 0.4 with it and `knock = false`.

How long it takes to find that out, the slowest request of the first seconds, median of three (313.91):

| round trip | 40 ms | 60 ms | 100 ms | 150 ms | 200 ms |
|---|---|---|---|---|---|
| | 0.5 s | 0.6 s | 1.1 s | 1.6 s | 1.9 s |

## Links that take shorter packets

Downloads in Mbit/s on a line of 2000 with 40 ms, one link of which takes 1450 bytes (313.05):

| the link | before | now |
|---|---|---|
| is the device's own | 600 | over 2000 |
| lies further on, and routers say so | 4 to 90 as TCP | over 2000 |
| drops what is too long without a word | 4 to 15 | 1600 in the first two seconds, then over 2000 |

**A look under TCP headers**, the first answer of all on a line of 40 ms, one link of which takes 1300 bytes
(314.72). With links of 1500 it takes 0.3 s.

| the link | before | now |
|---|---|---|
| is the device's own or the server's, or routers lower what the two ends say | never | **0.3 s** |
| lies further on, and routers say so | after 5.5 s, or never | **0.5 s** |
| drops what is too long without a word | never | **0.9 s** |

## The server

**Processor.** Seconds of one core to send 1 GB, at each kind of loss: the table is in
[Running a server](server.md#which-machine-to-take) (310.34, one download at a time).

**A flood of 150 000 packets a second from strangers**, on a server with one core: a download beside it had 2
Mbit/s and now has 980 to 1040. With no flood it has 2610 to 2880, as before (313.05).

**Restarting under a download** of 95 Mbit/s with 80 ms: the server was away for 0.11 s, the download paused
for 0.27 to 0.31 s, up to 0.5 with 3 % lost. All bytes were right, and none of 750 small packets was lost
(312.25).

**A port that is blocked** for 40 s: a connection that asks once a second waited 1.5 to 2.9 s at most, where
it had waited 49 to 58 (313.05).

**Little memory.** Held to 300 MB, a server uses 265 for 96 downloads of six clients at once (313.90).

## Your own machines

| | |
|---|---|
| a new machine, both behind routers that let nobody in and no server: until it is there | 5 to 10 s, eight times |
| two behind routers, first by way of a server, then directly | 37 ms, then 17 ms, within a second |
| the way between two is cut: until a third passes on | 0.4 to 0.9 s |
| a download between two servers, 200 Mbit/s, 150 ms, 2.5 % lost | 151 to 175 Mbit/s |
| a download by way of another server that cannot read it, one core each | 888 Mbit/s; `tsubasa-middle` had 328 |
| changing a server's settings from another machine | 1.4 s, of which it was away for a third |

(312.25 to 313.70, in namespaces; the first on three real hosts.)

## The score in the panel

Each server has a score from 0 to 100 for its line. One point goes for every 15 ms that an answer takes,
counted as a sender has to count it (the round trip and four times its variation), and one for every percent
lost there and back, before repair. Seconds in which nothing got through count as zero.

| the line | score |
|---|---|
| 30 ms | 98 |
| 150 ms | 90 |
| 180 ms, 8 % lost | 80 |
| 230 ms, 24 % lost | 61 |
