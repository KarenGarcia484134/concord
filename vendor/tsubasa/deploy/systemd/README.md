# Services for systemd

One unit for each program that stays running. [Running a server](../../docs/server.md#set-it-up-as-a-service)
has the steps for `tsubasa-tun`; for the others they are the same with another name.

| unit | reads | for |
|---|---|---|
| `tsubasa-tun.service` | `/etc/tsubasa/tun.env` | a server for yamabiko, or a VPN client |
| `tsubasa-server.service` | `/etc/tsubasa/server.env` | one application's UDP, at the far end |
| `tsubasa-middle.service` | `/etc/tsubasa/middle.env` | a relay in between |

```sh
install -m755 tsubasa-server /usr/local/bin/
install -d /etc/tsubasa
install -m600 deploy/systemd/server.env.example /etc/tsubasa/server.env      # set the password and the options in it
install -m644 deploy/systemd/tsubasa-server.service /etc/systemd/system/
systemctl enable --now tsubasa-server
journalctl -fu tsubasa-server
```

- **The password** goes into the `.env` file, which only root can read. `tsubasa-server` and `tsubasa-middle`
  run as a user of their own and cannot read a configuration file that is root's alone.
- **A configuration file** in place of options: `TSUBASA_FLAGS=-config /etc/tsubasa/server.toml`.
- **`systemctl reload tsubasa-tun`** reads the peers file again, and starts the new version or the new
  configuration if there is one. Open connections go on. After a change of the `.env` file it has to be
  `restart`, which cuts them.
- **Ports below 1024** work with `tsubasa-tun`. For the other two add `CAP_NET_BIND_SERVICE` to
  `AmbientCapabilities` and `CapabilityBoundingSet`.
- **A unit is not updated with its program.** Copy both when you update by hand.
