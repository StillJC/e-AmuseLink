# Remote connections

e-AmuseLink can serve its games to programs on other computers: a friend's emulator across the internet, a second PC
on your network, or many players on a dedicated server. Each connection uses TLS, and only clients holding a
**credential** issued by your server are accepted. Players connecting remotely do not run e-AmuseLink themselves;
their client program connects to your server directly.

This is off by default, and is not needed for cabinets and emulators on your own local network: those connect to the
game service directly, without credentials (see [LAN.md](LAN.md)). The two are independent and can be used together.

What it is and is not:

- It is the original game protocol, unchanged, carried inside TLS between an authorized client and your server.
- It is not for original arcade cabinets, which cannot do TLS (see "Original cabinets" below).
- The management page is never offered remotely. Use it on the server itself, or through an SSH tunnel.
- A credential identifies a client program, not a cabinet or a player, and does not make scores trustworthy: an
  authorized client can send any score it likes. Authorize people you trust.
- It does not make e-AmuseLink ready for open public hosting: there are no user accounts, sign-up, moderation or
  score validation.

## How it works

The server keeps a small certificate authority of its own, in the data folder's `remote` folder:

| File | What it is | Secret? |
|---|---|---|
| `remote/authority.key` | the authority's private key: whoever has it can authorize clients | **yes** |
| `remote/authority.crt` | the authority's certificate, which every client trusts | no |
| `remote/server.key` | the server's private key | **yes** |
| `remote/server.crt` | the server's certificate, for the names in `remote.names` | no |
| `remote/clients.json` | every credential issued: ID, name, fingerprint, dates, revocation. No keys | no, but keep it |
| `remote/clients.json.revoke-<ID>` | only while a revocation could not be saved (see "Changes that could not be saved") | no |

e-AmuseLink makes the `remote` folder open only to your account. If it already existed and other users of the computer
can read or change it, or (on Linux and macOS) a file in it, the remote listener does not start and no credential is
issued, until you restrict it (see "Keeping the remote folder private").

Authorizing a client makes a new key and certificate for it and puts them, with the authority's certificate, in one
**credential file**. The server records only the certificate's fingerprint, and keeps no copy of the client's key.
On every connection the client proves it holds a recorded, unexpired, unrevoked credential, and the server proves it
is the server the credential was issued by. Only then is the game protocol carried.

## Enabling

1. Choose a port, for example 8443, and the names clients will use to reach this computer: a host name
   (`games.example.net`), a LAN address (`192.168.1.20`), or both.
2. Add to `config.yml`:

   ```yaml
   remote:
     enabled: true
     host: "0.0.0.0"       # an address of this computer to listen on, or 0.0.0.0 (all IPv4) or :: (all)
     port: 8443
     names: ["games.example.net", "192.168.1.20"]
   ```

   `host` must be an IP address, written explicitly. `port` must differ from the game service's and the management
   page's. `names` lists 1 to 16 host names or IP addresses; a client must connect using one of them.
3. Start e-AmuseLink, or shut it down and start it again: restarting only the game service from the page is refused
   when enabling remote connections also turns on the page's sign-in (see "Managing a remote server"). On the first
   start it makes the authority and the server's certificate, and logs `remote connections accepted on …`. If the
   remote listener cannot start (the port is in use, the credentials list is damaged), the game service does not start
   either, and the reason is shown: e-AmuseLink never runs with remote connections half working.

Changing `names` takes effect at the next start: the server's certificate is reissued automatically. Clients need
nothing new, because they trust the authority, not the server's certificate.

**Network.** Clients must be able to reach the port: allow it in the computer's firewall, and on a home network
forward it from the router to this computer. Nothing else needs to be reachable. The game service's own port and the
management page stay on 127.0.0.1.

## Authorizing a client

On the management page, open **Remote**, enter a name for the client (for example `alex-laptop`) and how many days the
credential lasts (default 365), and choose **Issue credential**. Your browser downloads the credential file.

From the command line, with e-AmuseLink stopped:

```
e-AmuseLink remote authorize --out alex-laptop.pem "alex-laptop"
e-AmuseLink remote authorize --days 90 --out alex-laptop.pem "alex-laptop"
```

`--out` is required and must name a new file, which is written readable by your account only on Linux and macOS (on
Windows it takes the access of the folder it is in, so choose a private one). The command prints the credential's ID
and expiry, and never the key. If the file cannot be written, the credential is revoked at once: its key exists
nowhere else.

**Download confirmation.** e-AmuseLink cannot tell whether your browser actually saved a downloaded file. If sending
the file visibly fails, the credential is revoked and the page says so. If the download seems to have worked but the
file is missing (cancelled save dialog, blocked download), revoke that credential on the Remote page (its ID is in
the message after issuing, and it shows no requests) and issue a new one.

Then give the file to the client's operator **privately**: in person, on a USB stick, or through an encrypted
messenger. Anyone who has the file can connect as that client until it expires or is revoked. Delete your copy once it
is delivered. The file starts with a short readable description (credential ID, expiry, the authority's fingerprint,
the server's names and port), followed by PEM blocks.

**For the player** receiving a credential, setup is three things in their client program: your server's name or
address (one of `remote.names`), the port, and the credential file. No account, password or extra program is needed.

## Renewing, revoking and recovering

| Situation | What to do |
|---|---|
| A credential is about to expire | Issue a new one for the same client, give them the new file, then revoke the old one. Each credential is independent. |
| A file was lost, leaked, or a player should no longer connect | Revoke it: **Remote**, tick **confirm**, **Revoke**; or `e-AmuseLink remote revoke ID` while stopped. Issue a new one if they should keep playing. |
| A credential expired | It is refused automatically; issue a new one. |
| The server's certificate is near its end (it lasts 397 days) | Nothing: it is reissued automatically at start when less than 30 days are left. |
| You want to see who is authorized | **Remote** page, or `e-AmuseLink remote list`. |

Revoking takes effect at once: new connections, including resumed TLS sessions, are refused, and the next request on
a connection already open is answered 403 and the connection closed. A request that was already being served when
you revoked completes normally, under the usual rules (a result being saved is saved whole or not at all). Revoking
cannot be undone; issue a new credential instead.

### Changes that could not be saved

A revocation is reported done only once `remote/clients.json` is saved. If it cannot be saved (disk full, the file held
open by a backup or antivirus program, its access changed):

- the revocation is **in effect anyway** in the running e-AmuseLink, for new and open connections;
- the Remote page shows the credential as **revoked (not saved)**, every management page shows a warning, and the log
  records it;
- e-AmuseLink also tries to write a small marker file, `clients.json.revoke-<ID>`, which keeps the credential revoked
  after a restart even if the list itself still cannot be saved. The message says whether that worked;
- no new credential is issued until the list can be saved.

Fix the cause, then choose **Save again** on the Remote page (or revoke the credential again, from the page or with
`e-AmuseLink remote revoke ID`). No restart is needed. When it is saved, the warning goes away and any marker files are
removed.

If neither the list nor the marker could be written, the revocation lasts only while this e-AmuseLink runs. Before
stopping it, either fix the problem and save, or set `enabled: false` in the `remote` section of `config.yml` so that
the remote listener does not start again until you can revoke the credential durably. With the command line,
which exits at once, an unsaved revocation with no marker is reported as **not revoked**.

### Backups and restoring

The credentials list and the authority are kept apart from the database on purpose:

- **Restoring a database backup never undoes a revocation** and never brings back a credential: the `remote` folder is
  not in database backups and restoring does not touch it.
- **Restoring an older `remote/clients.json`, or an older copy of the whole `remote` folder, restores the
  authorization state of that time**: credentials revoked since then are accepted again, and credentials issued since
  then are refused. Before restoring one, write down which credentials you revoked after the copy was made, and
  revoke them again before enabling remote connections (set `enabled: false` while you do this).
- If you cannot tell which credentials were revoked since the copy, do not trust it: start a new authority (below)
  and issue new credentials to the clients that should keep playing.

Back up the `remote` folder separately, with e-AmuseLink stopped, to somewhere as private as the data folder: it holds
the authority's and the server's private keys. Copy it again after every revocation, or keep a note of revocations,
so that a restore never quietly brings one back.

### Lost, damaged or expired authority

At every start e-AmuseLink checks the authority: its certificate must be a current, valid authority certificate and
its key must be readable and match it. Otherwise the remote listener does not start (and so neither does the game
service), with the reason. A new authority is never made while anything from an old one remains (its other file, the
server's certificate or key, or `clients.json`), because that would silently cut off every client.

- **Restore** the `remote` folder from your copy, if you have one that is current (see above).
- **Start a new authority** otherwise, or when it has expired (it lasts ten years), or when its key may have been
  copied: stop e-AmuseLink, move the whole `remote` folder aside (do not delete it until the new setup works), start,
  and issue every client that should keep playing a new credential. Credentials from the old authority can never
  connect again.

The Remote page shows when the authority ends; the log warns from 180 days before. Credentials never last past it.
The server's certificate needs nothing from you: it is reissued at start when it is missing, for other names, or has
less than 30 days left.

### Missing or damaged credentials list

A missing `clients.json` means no credential is authorized: every client is refused until credentials are issued
again or the file is restored. A damaged one, or one with anything e-AmuseLink would not have written in it (unknown
fields, malformed IDs or fingerprints, duplicate entries, impossible dates, more than 1000 entries), stops the remote
listener from starting. In both cases e-AmuseLink fails closed: it never accepts a client it cannot find in a list it
fully understands.

The list is saved by writing a complete new file, `clients.json.tmp`, flushing it to disk, moving it to
`clients.json.new`, then renaming that over the list. The renames are atomic on Linux and macOS and are then flushed;
on Windows they are made with write-through, so a completed save survives a crash or power loss, but Windows does not
guarantee that replacing a file is atomic. If a save is interrupted, the next start completes it from
`clients.json.new` (an incomplete `clients.json.tmp` is ignored). `clients.json.new` is merged with `clients.json`, not
trusted to be newer: credentials are never removed and revocations are permanent, so the result keeps every credential
and every revocation either file records, and any revocation markers are applied on top. An older leftover
`clients.json.new` therefore cannot undo a revocation, even after `clients.json` was restored by hand; two files that
disagree about a credential stop the start, as damage.

`clients.json.new` and the markers are removed only once the result is saved. If it cannot be saved at start, the
recovered revocations still hold, the Remote page reports them as not saved, and the files stay, so every later start
recovers the same state until a save succeeds. A credential whose issuing failed may appear in the recovered list; its
key was never handed out, so it authorizes no one: revoke it.
The same applies on any file system, but use a local disk (NTFS, ext4, APFS) for the data
folder, not a network share or a FAT/exFAT stick.

### Keeping the remote folder private

The keys are refused if other users of the computer can read or change the `remote` folder (or, on Linux and macOS, a
file in it). To fix it:

- Linux and macOS: `chmod 700 remote` and `chmod 600 remote/*` in the data folder.
- Windows: in the folder's Properties, Security, Advanced, disable inheritance and leave access only for your account,
  SYSTEM and Administrators.

If others could read the keys before you fixed it, assume they were copied: start a new authority (above).

## Limits

| Limit | Value |
|---|---|
| Connections open at once (all clients, handshakes included) | 64; more wait to be accepted |
| Requests in progress per credential | 8; more are answered 503 |
| Requests per credential | bursts of 120, then 20 a second; more are answered 429 |
| Request body | 1 MiB, also after decompression (as on this computer) |
| Request headers | 16 KiB |
| TLS handshake and request headers | 10 seconds |
| Reading a request / sending an answer | 30 seconds / 2 minutes |
| Idle kept-alive connection | 60 seconds |
| Credentials recorded | 1000, revoked and expired ones included (issue fails beyond that; S5 has no pruning) |

A cabinet sends a few requests when it starts and a few per game, so these leave room for several cabinets behind one
client.

## Update files

The game service never serves e-AmuseLink's own files, to this computer or to remote clients, whatever the `static`
configuration names: `config.yml`, the database at its configured path (also outside the data folder) with its
`-wal`, `-shm` and `-journal` files, the lock file, anything directly in the data folder, anything inside `backups`,
`logs` or `remote`, and anything named like a key or credential (`.pem`, `.key`, `.p12`, `.pfx`, `clients.json`).
Links and junctions are resolved first, and a hard link to the database, configuration, authority key, server key or
credentials list is recognised as that file. The log names each listed file withheld. Other files (update data)
are served as before.

A file named in a file list (`filelist`) is bound at start to the file it resolved to. Each request checks that the
configured path still resolves to that same file and that it is not one of e-AmuseLink's own; a link or junction
changed after start, or a private file put in its place, answers 404 until the next start. A URL path listed more
than once serves its last valid entry, on every listener, and the log says so. A URL path containing `:` or `*` is
not served.

Remote clients get only the game requests (`POST /` and `/services`) and the files named in file lists, at their
exact paths. A folder exposed whole (`expose_folders: true` with a folder that has no `filelist`) is served to this
computer only, over `127.0.0.1`: never to remote clients, and never to the local network ([LAN.md](LAN.md)).

Update files are matched by where they are and what they are called, not by their contents: a copy of private data
under another name in an update folder is served like any update file. Keep update files in their own folder.

## Logging and privacy

Requests from remote clients are logged like local ones (method, route, status, time) with the credential's ID added.
Client addresses, names, certificates and keys are never logged. The HTTP server's own messages are never logged
either, since they can quote what a client sent: each is sorted into a category (failed handshake, failed accept,
request failure, other) and counted, and a fixed description of the category is logged at most once a minute. Failed
connections (no or invalid certificate, revoked credential, plain HTTP) are counted this way. The
Remote page shows counts, each credential's last request time and request counts since start; nothing of this is
saved.

## Managing a remote server: SSH tunnel

The management page listens on 127.0.0.1 of the server only. To use it from another computer, forward it through SSH:

```
ssh -L 8081:127.0.0.1:8081 you@your-server
```

With remote connections enabled, the page asks for signing in (`management.sign_in: false` turns that off, and `true`
keeps it when remote connections are disabled). That is decided when e-AmuseLink starts. If `config.yml` is then
changed so that signing in is needed, or no longer needed, the game service keeps running as it is, the Overview says
so, and nothing is started or restarted with the new file until e-AmuseLink itself is shut down and started again.
Open the access link the server printed (or start e-AmuseLink on the server with `--no-browser` and copy the link) in
your own browser as `http://127.0.0.1:8081/login#…`. The tunnel encrypts and authenticates the connection; nothing
about the management page is exposed to the network.

## Running a dedicated server

On a Linux server, run `e-amuselink --headless --data /srv/e-amuselink` under your service manager, with the `remote`
section enabled. `--headless` has no management page, so issue and revoke credentials with the `remote` commands
while it is stopped, or run without `--headless` and use the page through an SSH tunnel. Keep the data folder readable
by the service's account only.

Any server, whether a LAN computer, a rented machine, a small board or a future community server, uses the same
protocol and the same steps. There is no built-in or privileged "official" server.

## Original cabinets

Original System 573 cabinets speak only the original plain-HTTP protocol, which has no usable authentication. They
cannot use the remote listener. On a trusted local network they connect to the game service itself, at the server's
local network address ([LAN.md](LAN.md); not yet tested with a cabinet). They are told addresses there that remote
clients are not: a remote client's cabinet is always told `server.services_host`. For a cabinet somewhere else, a
future option is a separate, trusted gateway on the cabinet's own network segment: a small device that receives the
cabinet's plain requests on an isolated link and forwards them over this TLS listener with its own credential. That
gateway is not part of e-AmuseLink and has not been built or tested.

## Not tested

- ArcadeDuck's remote mode: ArcadeDuck does not have one yet (see `docs/REMOTE_CLIENT.md`).
- Connections over the internet, through NAT and port forwarding, and from IPv6 clients. Tested: loopback on Windows
  and Linux, with Go, Python (OpenSSL) and curl (OpenSSL) clients.
- Small boards and low-resource systems.
- File systems other than NTFS and ext4 (the interrupted-save recovery is tested by simulating the files a crash
  leaves, not by cutting power).
