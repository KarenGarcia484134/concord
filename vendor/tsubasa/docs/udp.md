# One application, or a whole machine without yamabiko

yamabiko is the client for most people, and the only one whose downloads stay fast when packets are lost. The
programs here are for two other cases:

- [the UDP of one application](#one-applications-udp): a WireGuard tunnel, a game server;
- [a whole machine that runs no yamabiko](#a-whole-machine).

## One application's UDP

`tsubasa-server` runs in front of the application at the far end, `tsubasa-client` on your side. Neither needs
root. Lost packets are rebuilt between them, and the application notices nothing.

Here for a WireGuard server that listens on port 51820. On its machine:

```sh
export TSUBASA_PASSWORD='a long random secret'
tsubasa-server -listen :15300 -upstream 127.0.0.1:51820 -fec
```

On yours:

```sh
export TSUBASA_PASSWORD='a long random secret'
tsubasa-client -listen 127.0.0.1:15301 -server server.example:15300 -fec -obfs
```

Now point the application at `127.0.0.1:15301`. For WireGuard that is the peer's `Endpoint`, and two more
things have to be right:

- **`MTU = 1340`** under `[Interface]`, at both ends. With the usual 1420 every full packet has to be cut in
  two.
- **A route to the server outside WireGuard**, if WireGuard carries all your traffic
  (`AllowedIPs = 0.0.0.0/0`): `ip route add SERVER-ADDRESS via YOUR-ROUTER`. Otherwise tsubasa's packets go
  into the tunnel that they carry.

WireGuard inside tsubasa is slower than WireGuard alone on a line that loses nothing, and much faster on one
that does. yamabiko in place of both is faster than either.

`-paths 4` uses four routes at once. [Difficult networks](difficult-networks.md) applies here as well, with
options in place of settings: `-look quic`, `-transport auto`.

## Through a machine in between

`tsubasa-middle` takes what a client sends and passes it on, with repairs of its own on each part of the way:

```sh
TSUBASA_PASSWORD='for the part before' TSUBASA_UP_PASSWORD='for the part after' \
  tsubasa-middle -listen :15300 -next server.example:15300 -fec
```

The client's `-server` is then the address of this machine. For yamabiko, let a server of
[your network](machines.md#by-way-of-another-server) do this instead: it reads nothing and is faster. Where
that is not possible, `via=` in yamabiko's link goes through `tsubasa-middle`, and the server takes what comes
that way with `-carry-listen`.

## A whole machine

`tsubasa-tun` is also a client. It sends all traffic of a machine through the server and has no rules:

```sh
export TSUBASA_PASSWORD='a long random secret'
tsubasa-tun -mode client -server server.example:15300 -tun-addr 10.9.0.2/24 -routes 0.0.0.0/0 -fec -obfs
```

Its TCP goes packet by packet, so downloads slow down when packets are lost: at 5 % they are several times
slower than with yamabiko, which also runs on a machine without a screen.
