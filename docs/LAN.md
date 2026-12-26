# Cabinets and emulators on your local network

By default e-AmuseLink serves the computer it runs on. It can also serve a **trusted local network**: several
emulators, original cabinets, or a small arcade. There are no accounts, passwords, certificates or codes for this;
cabinets connect with the original protocol, unchanged.

## Setting it up

1. Start e-AmuseLink. The management page opens in your browser (`http://127.0.0.1:8081`).
2. On **Configuration**, under Address, choose this computer's address on your network. For original cabinets, set
   Port to **80**. Save.
3. On **Overview**, press **Restart**. It then shows the address the games are given.

In `config.yml` the same is `server.host: "192.168.1.20"` (your address) and `server.port: 80`.

Give the computer a fixed address, in your router or in its network settings. If its address changes, the game service
does not start, and says which addresses the computer has now.

- **Which addresses:** private IPv4 only: 10.x.x.x, 172.16.x.x to 172.31.x.x and 192.168.x.x. e-AmuseLink listens on
  the one you choose, never on every connection at once, and refuses public addresses, `0.0.0.0`, IPv6 and names.
- **This computer** keeps working too: the game service also listens on `127.0.0.1` at the same port, which is where
  ArcadeDuck on this computer connects.
- **Firewall:** e-AmuseLink changes no firewall or router setting. Windows may ask whether to allow it on the network:
  allow it on **private** networks only. If it did not ask and cabinets cannot connect, allow incoming TCP connections
  to the game service's port from your local network.
- **Port 80 on Linux** is reserved. One way to allow it, repeated after each upgrade:
  `sudo setcap cap_net_bind_service=+ep ./e-amuselink`
- **Port 80 in use:** another web server on the computer must stop or move.

## Keep it on a network you trust

The original protocol has no usable protection. Anyone who can reach the game service can read card data in transit,
use any card number and send any score.

- **Never forward the game service's port from the Internet**, and do not run it on a public or guest network. For
  players elsewhere use remote connections, which are authenticated and encrypted: [REMOTE.md](REMOTE.md).
- The management page is **not** on the network. It stays on `127.0.0.1` whatever address the game service has, and is
  open to anyone using this computer.

## What games are told

A game asks the server where each service is, and the server answers with addresses. e-AmuseLink chooses them by the
address the request arrived on:

| | On this computer, and remote clients | On the local network |
|---|---|---|
| Services | `server.services_host` (`192.168.50.1`) | the chosen address, with the port unless it is 80 |
| Keepalive | `server.keepalive` (ArcadeDuck's) | the cabinet's own address, `127.0.0.1` |
| ee'mall shop | `eemall_shopserver.server_addr` (`192.168.50.1`) | the chosen address |

The values on the left exist only inside ArcadeDuck's virtual network, so they are replaced for the local network, and
one server can serve both at once. `config.yml` is not rewritten. **A value you changed yourself is never replaced:**
it is given to games on the local network too, unless `server.lan_services_host` says otherwise.

If the local network needs another address than the one chosen, such as a name or a port that is forwarded by a
gateway, set `server.lan_services_host` (Configuration, Advanced). Set it to `192.168.50.1` when what connects over
the network is an emulator with a virtual network like ArcadeDuck's; games are then told `192.168.50.1`, and the keepalive and ee'mall shop on
the left.

For the services' address on the local network, the first of these that applies is used:

1. `server.lan_services_host`, when it is not empty;
2. `server.services_host`, when you changed it from `192.168.50.1`;
3. the address and port the game service listens on.

`server.lan_services_host` never affects games on this computer or of remote clients.

Programs older than these settings refuse to start with a private `server.host`, `server.lan_services_host` or
`management.sign_in` in `config.yml`; set the host back and remove the others before going back to one.

## Update files

Files that a file list names (`static.folder` with a `filelist` in `config.yml`) are given to games on the local network
as well as to this computer and remote clients. A folder exposed whole (`static.expose_folders`) is not: only this
computer, connecting to `127.0.0.1`, gets it. List the files that cabinets on the network need.

## Original cabinets

**No original cabinet has been tested with e-AmuseLink yet.** What follows is what the games were seen to do in
ArcadeDuck, where their network unit and network are emulated, and what a real network would then need.

Seen in ArcadeDuck, with the games' own software:

1. The cabinet uses the network settings it has: its address, mask, gateway, two DNS servers, a DHCP server and a time
   server.
2. It looks up the name **`services`**, with no domain, at its DNS server.
3. It connects to that address on **port 80** and asks for the list of services.
4. Its NETWORK CHECK first pings three fixed addresses (`192.168.0.1`, `133.221.3.1` and `10.2.1.10`) and later the
   ones in the server's keepalive.

So a real cabinet should need:

- **A DNS server on your network that answers `services` with the server's address.** e-AmuseLink does not provide
  DNS, DHCP or time. Many routers and small DNS programs (dnsmasq, for example: `address=/services/192.168.1.20`) can.
  The cabinet must be set to use that DNS server.
- **The game service on port 80.** The first connection goes there before the server can say anything about ports.
- **An address on the same network** as the server, set as the cabinet's network unit allows.

Not known:

- Whether a real network unit does the same as the emulated one, and which of its settings an operator can change.
- Whether the games use a port other than 80 when the server names one. With the first connection on port 80, it does
  not arise.
- Whether NETWORK CHECK must succeed for play to go online. The three fixed addresses are not on a home network, and
  one is a public Internet address: `192.168.0.1` may be your router, and the others will normally not answer. Do not
  redirect real traffic for them without knowing your network.
- Whether a real cabinet accepts its own address in the keepalive. If not, set `server.keepalive` to addresses on your
  network that answer pings, for example `pa=192.168.1.1&ga=192.168.1.1&ping=ping://192.168.1.20`.
- How ee'mall behaves on any setup.

## Emulators on other computers

ArcadeDuck's `NetworkUnitServer` currently accepts addresses of its own computer only (127.x.x.x), so an ArcadeDuck on
another computer cannot connect directly yet. Each can run its own e-AmuseLink. Other emulators that can reach a server
on the network use the chosen address and port; whether they need `server.lan_services_host` depends on how they
present the network to the game.

## The Cabinets page

Cabinets that connect over the network are marked **LAN**, with the address they had, beside those on this computer
(**Local**) and those of remote clients (**Remote**). A cabinet that uses two addresses is two entries. Nothing proves a
cabinet is what it says: the model and PCBID are what it reported.
