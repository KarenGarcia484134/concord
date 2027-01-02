# Your own machines as one network

Make your computers and servers one network, and from any of them you reach what is on the others by name,
wherever they are:

- `http://nas.internal:8096`, `ssh server`, a shared folder, a remote desktop;
- what stands on the network behind a machine, at the address that it has there;
- the internet, by the line of any of them;
- the settings of their yamabiko or tsubasa.

There is no central server and nothing to register with. Machines talk directly where the routers between them
allow it, and otherwise by way of one of the others, which cannot read what it passes on. No port has to be
opened at home.

- [Start a network](#start-a-network)
- [Reach something](#reach-something)
- [Go out by another machine](#go-out-by-another-machine)
- [Look after a machine from another](#look-after-a-machine-from-another)
- [Share one thing with a friend](#share-one-thing-with-a-friend)
- [Who may do what](#who-may-do-what)
- [By way of another server](#by-way-of-another-server)
- [The commands](#the-commands)
- [Good to know](#good-to-know)

## Start a network

**On a computer or phone**, on the *Machines* page of yamabiko's panel:

1. **New network**. Save the key that it shows: it gives you your network back if every machine is lost. It is
   shown once and kept nowhere.
2. **Add a machine** makes an invitation. It is good for one machine and one day.
3. On the other machine, also under *Machines*: **Join**, and paste it.

**On a server** that runs `tsubasa-tun`: choose *Server* when you add the machine, and then, there:

```sh
tsubasa-tun mesh join /etc/tsubasa/mesh 'tsubasa-join:…'
echo 'mesh = "/etc/tsubasa/mesh"' >> /etc/tsubasa/exit.toml && systemctl reload tsubasa-tun
```

**On a machine without a panel** that runs yamabiko: `echo 'tsubasa-join:…' | yamabiko -config FILE -join`.

yamabiko has to run with its network adapter, not as a proxy. A network without any server works too: two
laptops behind two home routers find each other within seconds. One machine that is always reachable makes it
quicker.

## Reach something

A machine is `NAME.internal`, and mostly `NAME` alone is enough. Whatever listens on its network is reached at
its usual port. What listens on `127.0.0.1` only is not.

What stands behind a machine, on its home network, is reached at the address that it has there, as
`http://192.168.1.20`. Name that network once, in the panel, for the machine that it is behind. It has to be
another one than the network that you are in: two homes that both use 192.168.1.0/24 cannot be told apart.

The *Machines* page lists what each machine offers, with links.

## Go out by another machine

A machine that may be an exit is one more server in yamabiko's list, under its name: `home.internal`. Choose
it on the front page, or use it in a rule. `near>home.internal` goes by way of `near` and no other way, and
`near` cannot read any of it.

## Look after a machine from another

On the *Machines* page you change another machine's settings, read its log, switch its exit and update it. You
cannot lock yourself out: a change is on trial, and is undone after a minute if you no longer reach the
machine.

## Share one thing with a friend

A port of a machine, an address behind it, or its internet line can be shared with somebody else's yamabiko:
**Share** on the *Machines* page. Your friend pastes what it gives under **Receive**, has that one thing and
sees none of your other machines. You can take it back at any time.

## Who may do what

| right | allows a machine to |
|---|---|
| `open` | reach what is on the others, and behind them |
| `leave` | go out to the internet by the others |
| `manage` | change the others' settings and update them |
| `admit` | add machines, change their rights, put them out |
| `exit` | take the others' traffic out to the internet |
| `relay` | pass traffic on between two others |

A computer or phone of yours gets the first four, a server the last two and `leave`. So whoever breaks into a
server does not get into your other machines. A machine can only put out those that came after it, and
whatever a stolen machine has signed ends with it.

## By way of another server

You have a server with a good line to you, `near`, and another with the exit you want, `far`. Put both into
one network. Then:

- **For yourself**: join with your computer too, and choose `near>far.internal` as the exit.
- **For everybody who uses `near`**, with nothing changed at their end: `out = "far"` in `near`'s `exit.toml`.
  `near` opens their connections and sees where they go.
- **For a friend, without `near` reading anything**: give the friend a password at both. In `near`'s peers
  file `to = "far"` takes the place of `ips`:

  ```toml
  # near: /etc/tsubasa/peers.toml          # far: /etc/tsubasa/peers.toml
  [friend]                                 # [friend]
  password = "one long random secret"      # password = "another one"
  to = "far"                               # ips = ["10.9.0.7"]
  ```

  The link is printed at `far`, with the address of `near` and the password there:

  ```sh
  tsubasa-tun -config /etc/tsubasa/exit.toml -link ADDRESS-OF-NEAR -via-password 'one long random secret'
  ```

A machine that is only to pass traffic on, and is in nobody's network, runs `tsubasa-middle`
([One application](udp.md#through-a-machine-in-between)).

## The commands

What the panel does, `tsubasa-tun mesh` does on a server:

```sh
tsubasa-tun mesh new /etc/tsubasa/mesh rome                     # starts a network; prints its key
tsubasa-tun mesh change /etc/tsubasa/mesh rome -at 203.0.113.5:15300   # where rome is reached
tsubasa-tun mesh invite /etc/tsubasa/mesh -can own -key KEY     # a line for a computer; -can server for a server
tsubasa-tun mesh join /etc/tsubasa/mesh 'tsubasa-join:…'        # on the new machine
tsubasa-tun mesh share /etc/tsubasa/mesh nas:8096               # a line for one thing; also nas:192.168.1.20:80, rome:*
tsubasa-tun mesh show /etc/tsubasa/mesh                         # the network as this machine knows it
```

## Good to know

- Strangers on the internet do not reach your machines. It is for your own, and for the friends you share
  with.
- Between two routers that give every connection another port, IPv4 goes by way of a machine that both reach.
  With no such machine, the panel says why it does not work.
- Machines without a server find each other again through BitTorrent's public directory, where they leave
  sealed notes. `find = false` under `[mesh]` turns this off.
