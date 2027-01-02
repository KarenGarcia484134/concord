# Difficult networks

Some networks slow UDP down, cut it off, or block it. tsubasa can look like something else, and go on where a
connection is cut.

- [What to try](#what-to-try)
- [Where to set it](#where-to-set-it)
- [Look like a browser](#look-like-a-browser)
- [Go as TCP](#go-as-tcp)
- [Where each connection is cut after a few packets](#where-each-connection-is-cut-after-a-few-packets)

## What to try

| what happens | try |
|---|---|
| it works, and you want it to look ordinary | [look like a browser](#look-like-a-browser) |
| it stands still for minutes at a time | the same: a network that cuts one website off by its name is then met with another name |
| it connects and is slow, whatever the server | [go as TCP](#go-as-tcp) |
| it does not connect at all, or not at one place | [go as TCP](#go-as-tcp) |
| the first page begins to load and stops, always | [cut after a few packets](#where-each-connection-is-cut-after-a-few-packets) |

Without any of it nothing in the packets says what they are: they look random from the first byte to the last.
That is enough in most networks.

## Where to set it

Each server has settings of its own for this, in yamabiko and not at the server.

**In the panel**: *Settings*, *Servers*, and the server.

**In a file** they are part of the server's link, behind the `?`, with `&` between them:

| in the panel | in the link | |
|---|---|---|
| *Disguise*: As a visit to a site | `look=quic`, in place of `obfs=tls` | [look like a browser](#look-like-a-browser) |
| *Site* | `sni=www.example.org` | the website; without it yamabiko chooses one |
| *Transport*: The faster of both | `transport=faketcp-auto` | [go as TCP](#go-as-tcp) where that does better |
| *Transport*: Fake-TCP | `transport=faketcp`, with `look=tls` | always go as TCP |

```toml
nodes = ["tsubasa://PASSWORD@server.example:443?look=quic#home"]
```

**With many devices** it is less work at the server: put `look = "quic"` into its `exit.toml`, and
`transport = "auto"` for the third row, and [print the links](server.md#set-it-up-as-a-service) again. They
then have it.

## Look like a browser

With `look=quic` each connection opens as Chrome opens an HTTP/3 connection to a website, and the packets keep
that form. Whoever tries your server to see what it is finds that website there.

- **Listen on port 443** at the server (`listen = ":443"`): that is where browsers go.
- **The website** is chosen by yamabiko, and changed when a network cuts one off by its name. The log says so.
  One of your own has to serve HTTP/3; best is a name of yours that leads to the server, with the site behind
  it (`look-site = "HOST:443"` in the server's `exit.toml`).
- Nothing else has to be set at the server.

[How it works](how-it-works.md#looking-like-a-browser) has what is copied, and the
[threat model](../THREAT-MODEL.md#on-the-way) what a network can see.

## Go as TCP

With `transport=faketcp-auto` yamabiko uses UDP, and tries the same packets with TCP headers beside it. It
keeps whichever carries more, and changes over at once when UDP stops. At the server this takes
`transport = "auto"`, and its port open for TCP too.

It needs root on Linux and macOS. On Windows it needs two files of
[WinDivert](https://github.com/basil00/WinDivert/releases) beside `yamabiko.exe`
([how](https://github.com/AFK-in-RL/yamabiko/blob/main/docs/systems.md#windows)). Phones cannot do it and stay
with UDP.

## Where each connection is cut after a few packets

Russia's firewall does this to connections to many data centres abroad, and other networks may. The tunnel
comes up, the first page begins, and then everything stops. yamabiko's log says
`flows to ADDRESS are cut after 20 datagrams or so`, and from then on it goes by one connection after another.
Messages and small pages work like that; downloads run at about 1 Mbit/s.

**First update both ends.** On a home line in such a network, connections that the server begins were not cut.
A new yamabiko has a new server begin them, finds out by itself whether that helps, and says
`flows to ADDRESS that the server begins go on`. Then you have full speed, by whatever site's name, and need
nothing of what follows. It cannot help where the router or the provider gives each connection another port,
as many mobile networks do.

If it does not say so, in this order:

1. **Give a name that gets through, at a port where it does.** Such networks let some websites pass:

   ```toml
   nodes        = ["tsubasa://PASSWORD@server.example:443?look=quic&sni=a.example.org,b.example.org#home"]
   server-ports = [443, 8443]
   ```

   Put in sites that load at full speed for you. With several, yamabiko finds one that works. In one such
   network a name helped at UDP ports 443 and 8443 and at no other, so go to these two (in the panel: *Wire*,
   *Server ports*). The server stays as it is, if its provider lets both in; where it does not manage its own
   firewall, let it listen there: `listen = ":443,8443"`.

   Tell nobody which name works: once it is on a public list it does not work for long. yamabiko's log does
   not name those you gave. The server's log does, so take them out before you show it.
2. **Try TCP**: `transport=faketcp-auto`. A name that does nothing over UDP may work there.
3. **Use an address that is not cut.** A small machine in another network that forwards a port to your server
   is enough: add `&also=ITS-ADDRESS:PORT` to the server's link. Or put a second server into
   [your network of machines](machines.md#by-way-of-another-server).

If your server is to stay away from some network altogether, tell its firewall:
`iptables -A OUTPUT -d 203.0.113.0/24 -j REJECT`.

`renew-flows = false` in yamabiko's file switches all of this off, and `knock = false` only that the server
begins connections.
