# Threat model

What tsubasa and yamabiko protect you from, how, and what depends on the way you run them.

**In short.** Networks on the way cannot read or change what you send. They can see that you talk to your
server, when, and how much. The server sees which sites you go to.

- [Against whom](#against-whom)
- [What is protected](#what-is-protected)
- [What to know](#what-to-know)
- [Advice](#advice)
- [How it is tested](#how-it-is-tested)

## Against whom

1. **A network on the way.** It sees every packet, and can drop, delay, repeat and invent packets. It sorts
   traffic by its looks, and tries servers to see what answers.
2. **Somebody who records everything** and tries to read it later.
3. **Other people on the same server**, where each has a password of their own.

Somebody who has your password, runs your server or is in your computer is none of these.

## What is protected

"Tested" means that one of the project's tests tries it.

| against | by | |
|---|---|---|
| reading or changing what you send | a fresh X25519 exchange for each session, then AES-256-GCM for each packet | tested |
| reading a recording later, with a quantum computer | ML-KEM-768 beside X25519. It holds even if the password becomes known | tested |
| guessing the password from a recorded handshake | Argon2id: 64 MB and three passes for each guess. With a long random password that leads nowhere | tested |
| packets and handshakes played again | a number in each packet; handshakes are good for two minutes and once | tested |
| trying the server | it says nothing to anybody without the password. With a look it is a real website to them | tested |
| being sorted by fixed bytes | obfuscation: nothing in a packet is fixed | tested |
| being recognised as a tunnel | the look: connections open like Chrome's, and packets have the form of HTTP/3 or TLS | tested, and tried on a real line |
| UDP being blocked | the same packets with TCP headers | tried on a real line |
| the network you are in leading traffic around the tunnel ([CVE-2024-3661](https://nvd.nist.gov/vuln/detail/CVE-2024-3661)) | such routes are covered by narrower ones within milliseconds | tested on Linux; the same code elsewhere |
| somebody on your network reaching the tunnel's address ([CVE-2019-14899](https://nvd.nist.gov/vuln/detail/CVE-2019-14899)) | such packets are dropped, on Linux and Windows | tested on Linux |
| another program in the place of an update | only what the author has signed (Ed25519), and only newer versions | tested |
| other users and web pages on your machine giving orders | orders are taken by a file that only the owner can open; at an address there is only what tells how it does | tested |
| broken input | everything that reads what strangers send is fuzzed | tested |

## What to know

### On the way

- **When and how much.** The sizes and times of packets are those of your traffic. Somebody who sees both your
  line and the server's can match them.
- **With a look**, the opening of each connection is Chrome's, and every packet after it keeps that form. The
  website's name can be read on the way, as with any browser, and the address is your server's. The look is of
  the form, not of how much goes when.
- **Every link that a server prints has obfuscation or a look.** Packets without either can be recognised, and
  a client without either says so when it starts.
- **Going as TCP is for networks that slow or block UDP.** The packets have TCP headers and nothing is sent
  again, which a device that follows the whole connection can see.
- **A session's keys last until it is made anew**: within a day under a look, otherwise when an end restarts
  or the network changes.

### At the server

- **It sees where you go**, like any exit. Passing through a second machine that is not trusted does not
  change that.
- **It is as open as its machine.** Its users reach the internet, and the private networks that the machine is
  on. They do not reach what listens on the machine's loopback only, nor the addresses at which clouds hand
  out their machines' credentials. If you serve others from inside a network of your own, keep them out of it
  with the machine's firewall.
- **Give each person a password** (`peers`). Whoever shares one can take another's address in the tunnel, and
  with it answers that are not theirs.
- **Strangers under a look are passed on to a website** from your server's address. Whoever has a password can
  choose which. A stranger gets at most three times what they sent until their address is confirmed, and 1024
  such connections are carried at once over UDP, 512 over TCP.

### On your device

- **When yamabiko stops, or begins again**, traffic goes out directly until it runs. Android can block that
  for good (*Block connections without VPN*).
- **DNS.** Names are asked through the tunnel. On Windows the system's own resolver is kept from asking the
  network you are in. Still asked there are names that only that network can know, such as `nas.lan`. A DNS
  server that a program picks for itself is reached like any other address. With `dns = []`, and with
  `tsubasa-tun` as a client, the system's DNS stays as it is.
- **IPv6** is refused while yamabiko runs, unless the configuration says otherwise. `tsubasa-tun` as a client
  routes only what it is told, so IPv6 goes beside it.
- **`tsubasa-tun` as a client lets connections in** from the server's side. yamabiko does not, unless `let-in`
  is on.

### In a network of your own machines

- **Machines that may add others are trusted.** Whoever gets into one can add machines and put out those that
  came after it. A server cannot do that unless you allow it.
- **The network's key** gives the whole network to whoever has it. An invitation lets in whoever uses it
  first, for a day. Send both as you would a password.
- **Every machine knows** the others' names and addresses and how far they are. One that passes traffic on
  sees who talks to whom, when and how much, but not what.
- **A machine with `manage`** can read the others' logs and settings, passwords in them included, and send
  their traffic out elsewhere. It cannot run other programs there.
- **A machine that was put out** is refused by each of the others as soon as that one hears of it.

## Advice

**If you run a server**

- Use a long random password, one for each person: `openssl rand -hex 24`.
- For a look, listen on UDP port 443. `look-site = "NAME:443"` makes the server that website from the start;
  otherwise strangers get no answer until a device with a look has connected.
- Leave the firewall rules on. They let strangers in at 1000 packets a second for each address and 10 000 in
  all, so a flood does not take time from your users.
- With `gateway`, anybody can send UDP to a port that a user has gone out by in the last two hours. Games need
  that. `firewall = false` lets in answers only.

**If you use a client**

- A link contains the password: keep it like one. Take a subscription only from somebody you trust, because it
  decides where your traffic goes.
- On Windows, going as TCP needs WinDivert, a driver with the rights of the system. Take it from its official
  release and check its signature.

## How it is tested

These run before each release. The public repositories have those of the handshake and the keys, of what is on
the wire, and a run of each layer ([CONTRIBUTING.md](CONTRIBUTING.md)).

| | |
|---|---|
| `crypto` | the handshake: replayed, old and forged ones; `FuzzAccept` |
| `relay` | `TestServerSilentToProbes`: nothing is said to strangers |
| `internal/mimic` | QUIC protection against RFC 9001's examples; a real browser's opening read back; limits of what is passed on; fuzzing |
| `internal/obfs`, `frame`, `stream`, `mesh`, `approute`, `names`, `subscribe` | fuzzing of everything that reads foreign input |

[PROTOCOL.md](PROTOCOL.md) has every byte that goes over the wire, and the steps of the handshake. Problems:
[SECURITY.md](SECURITY.md).
