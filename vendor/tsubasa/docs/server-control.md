# Managing a server from a program

`tsubasa-tun` answers HTTP on its own machine, for a control panel or a script that adds people, counts
traffic or changes settings while the server runs.

```toml
control = "unix:/run/tsubasa-tun.sock"      # in exit.toml, or as the option -control
```

```sh
curl --unix-socket /run/tsubasa-tun.sock http://localhost/v1/users
```

- [Who may use it](#who-may-use-it)
- [People](#people)
- [Settings and versions](#settings-and-versions)
- [Your own machines](#your-own-machines)
- [Rules that hold](#rules-that-hold)

## Who may use it

There is no password. The socket file belongs to whoever may write the configuration, and nobody else on the
machine can open it.

At an address, `control = "127.0.0.1:9301"`, every program on the machine can ask. Only `GET /v1/users`,
`GET /v1/flows` and `POST /v1/reload` are there. Other addresses than the machine's own are refused.

## People

People are in the [peers file](server.md#a-password-for-each-person). To change them, write the file anew and
ask the server to read it. Write to a temporary file first and rename it, so that nobody ever reads half of
it.

**`POST /v1/reload`** reads the file again:

```json
{"added": ["anna"], "changed": [], "removed": ["bob"], "sessions_closed": 1,
 "final": [{"name": "bob", "bytes_from_client": 81234, "bytes_to_client": 5512345}]}
```

Whoever stayed the same notices nothing. Whoever was removed, refused (`refuse = true`) or got another
password or address is cut off at once. `final` has the last count of those removed. If the file has a
mistake, nothing changes and the answer is 400 with `{"error": "…"}`.

**`GET /v1/users`**:

```json
[{"name": "anna", "sessions": 1, "flows": 12, "bytes_from_client": 81234, "bytes_to_client": 5512345,
  "since": "2026-12-30T08:00:00Z"}]
```

The bytes are those that crossed the network. They only grow, from `since` on, and start at zero when the
server starts: keep the last value if you bill by them. Somebody whose device sleeps has no session.

**`GET /v1/flows`**: each open connection.

```json
[{"user": "anna", "kind": "tcp", "to": "www.example.com:443", "bytes_from_client": 1034, "bytes_to_client": 20480,
  "opened": "2026-12-30T08:12:09Z"}]
```

What a client sends packet by packet is counted under `users` only.

## Settings and versions

| request | |
|---|---|
| `GET /v1/about` | `program`, `version`, `system`, `began`, `on_trial` |
| `GET /v1/settings` | every setting with its value, its default and what it means |
| `POST /v1/settings` | changes some: `{"transport": "auto", "max-rate": null}`; `null` takes a setting out. Passwords, and what the command line gives, cannot be changed |
| `POST /v1/settings/keep` | keeps what is on trial |
| `GET /v1/update` | the newest release, and whether it is newer: `{"release": "314.72", "newer": false}` |
| `POST /v1/update` | becomes that release. `{"release": ""}` says that it is that already |
| `POST /v1/restart` | starts anew in place, if the settings are right |
| `GET /v1/logs?after=N` | `{"last": M, "lines": [{"n": 1, "text": "…"}]}`. With `&wait=1` it answers once there is a new line |
| `POST /v1/run` | runs `tsubasa-tun` with other arguments, `{"args": ["-version"]}`, and answers with what it prints. No other program and no shell |

**Changes are on trial.** After `POST /v1/settings` or `/v1/update` the server starts anew within a second and
answers with `trial_ms`. Ask it something, and then `POST /v1/settings/keep`. If you do not within that time,
or it does not start, it goes back to what it had. So a wrong setting cannot lock you out. Open connections go
on, as with [`systemctl reload`](server.md#updating).

## Your own machines

On a server that is one of [your own machines](machines.md):

| request | |
|---|---|
| `GET /v1/map` | the network as this server knows it |
| `POST /v1/map` | what `tsubasa-tun mesh` does: `{"Do": "invite", "Can": "own"}`, `{"Do": "share", "Only": [{"Of": "nas", "What": ":8096"}]}`, or `change` and `out` with `Who` |
| `POST /v1/out` | where this server's users go out: `{"out": "attic"}`, `{"out": "near>attic"}`, or `""` for its own line |

## Rules that hold

Within `/v1`, fields are added but never removed or given another meaning. An error is a status of 400 or
above with `{"error": "…"}`. The server keeps no other record of people than the file: after a restart it
reads that.
