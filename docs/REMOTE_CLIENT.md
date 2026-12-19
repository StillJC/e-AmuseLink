# Remote client specification

How a client program, such as a future ArcadeDuck remote mode, connects to an e-AmuseLink server's remote listener.
It is written for implementers. Operators: see `docs/REMOTE.md`.

Status: the server side is implemented and tested with synthetic clients (Go, Python/OpenSSL, curl/OpenSSL) on
Windows and Linux. No ArcadeDuck remote mode exists yet; nothing here has been tested with ArcadeDuck.

## 1. Model

A client has two modes:

- **Local:** the cabinet's network traffic goes to an e-AmuseLink on the same computer, over plain HTTP on IPv4
  loopback, as today (`[ArcadeSystem573] NetworkUnitServer = 127.0.0.1:8080`).
- **Remote:** the same traffic goes to an e-AmuseLink on another computer, inside a TLS connection authenticated in
  both directions with a credential file the server's operator issued.

In remote mode the player needs no e-AmuseLink of their own, and no local relay or companion program. The client
opens the TLS connection itself. Every remote server, whether a LAN computer, a rented server or a community server,
works the same way; a client should not build in any server address.

The configuration a remote mode needs is three values, all supplied by the server's operator:

| Value | Example | Notes |
|---|---|---|
| Server host | `games.example.net` or `192.168.1.20` | must be one of the server's certificate names (`remote.names`) |
| Port | `8443` | |
| Credential file | `alex-laptop-7d5b8d2d86ea6453.pem` | private; see §4 |

## 2. Transport

1. Open a TCP connection to host:port (IPv4 or IPv6, as the host resolves).
2. TLS handshake:
   - **Versions:** TLS 1.3 or TLS 1.2. Nothing older.
   - **TLS 1.2 cipher suites** (the server's key is ECDSA P-256): `TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256`,
     `TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384`, `TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256`. TLS 1.3 uses its
     standard suites.
   - **SNI:** send the server host name. Omit it when the host is an IP address, as TLS requires.
   - **ALPN:** optional. If sent, offer `http/1.1` and/or `http/1.0`. A client offering only `h2` is refused.
   - **Server verification:** verify the server's certificate chain against **only** the authority certificate in
     the credential file (the second certificate, §4), not the system trust store. Then verify that the certificate
     names the host configured: a DNS name against its DNS names, an IP address against its IP addresses. Never
     disable either check. A failed check is a refusal to connect, not a warning.
   - **Client certificate:** present the client certificate from the credential file and prove its key. The server
     requires it; without it the handshake fails.
3. The connection then carries HTTP/1.0 or HTTP/1.1 (§3).

Standard TLS libraries do all of this from configuration alone: OpenSSL (`SSL_CTX_use_certificate_chain_file`,
`SSL_CTX_use_PrivateKey_file` and `SSL_CTX_load_verify_locations` on the authority's PEM, plus `SSL_set1_host`),
mbedTLS, BoringSSL, Go's `crypto/tls`, Python's `ssl`. On Windows, Schannel needs the certificate and key imported as
a certificate context with a private key first: decode the PEM blocks, import the PKCS#8 key with
`NCryptImportKey` (or build a PFX), and validate the server chain against the authority with a custom chain engine
or `CertGetCertificateChain` plus a root comparison, since the authority is not in the Windows store. TLS 1.3 in
Schannel needs Windows 11 or Server 2022; on Windows 10 (including LTSC 2019/2021) Schannel negotiates TLS 1.2, which
the server accepts. A client bundling OpenSSL or mbedTLS avoids the Schannel work.

## 3. Requests and answers

The original protocol is carried unchanged: the bytes the emulated cabinet sends to its service host are written
into the TLS connection, and the server's answer is returned to the cabinet. The client does not need to parse,
rewrite or reconstruct requests.

- **HTTP version:** the games send HTTP/1.0. The server accepts HTTP/1.0 and HTTP/1.1, and answers HTTP/1.0
  requests as HTTP/1.0 with `Content-Length` (or by closing the connection) and then closes the connection, exactly
  as the local game service does. The answer to a request over the remote listener is byte for byte the answer the
  local game service gives to the same request, except for the `Date` header and data that differs from request to
  request anyway (the order of `services.get` items, for example).
- **Routes:** `POST /` and `POST /services` (game requests), and `GET` of the update files the server's
  operator listed, at their exact paths. Anything else is answered 404, including paths with unusual escapes, folders
  the operator exposed whole, and private files of the server's data folder. The management page is not there.
- **Headers:** the original headers pass unchanged: `X-Eamuse-Info` (RC4) and `X-Compress` (`lz77` or `none`), and
  the answer's `X-Eamuse-Info`. The `Host` header may be the cabinet's own (`192.168.50.1`): the server ignores it.
  Request headers are limited to 16 KiB in all.
- **Bodies:** at most 1 MiB, also after decompression.
- **Identity:** the server identifies the client by the TLS client certificate only. Headers such as
  `X-Forwarded-For`, `Forwarded` or any custom one never change who the server thinks the client is. The cabinet's
  own model and PCBID in the request are recorded as the cabinet reported them; the server notes which credential
  they came through. One credential may serve several cabinets.
- **Service discovery:** `services.get` returns the addresses the server's operator configured for games
  (`services_host`, for ArcadeDuck `192.168.50.1`), not the address the client connected to. The client keeps
  sending everything the cabinet addresses to its service host through the TLS connection; it must not try to
  connect to the advertised address itself. The keepalive and NETWORK CHECK addresses are answered by the client on
  its virtual network as in local mode.

Example: a cabinet's service discovery, as sent inside TLS (synthetic values):

```
POST / HTTP/1.0
Host: 192.168.50.1
Content-Type: text/xml
Content-Length: 116

<?xml version="1.0"?><call model="C39:J:A:A:2004000000" srcid="0140010203040506070B"><services method="get"/></call>
```

answered (headers abridged):

```
HTTP/1.0 200 OK
Content-Type: application/octet-stream
Content-Length: 692

<response status="0"><services method="get" expire="600" mode="operation"><item name="local" url="http://192.168.50.1/"></item>…</services></response>
```

The same request through OpenSSL's command-line tools, for checking a server by hand:

```
curl --http1.0 --cacert authority.pem --cert alex.pem --key alex.pem \
     -H "Content-Type: text/xml" --data-binary @services-get.xml https://games.example.net:8443/
```

(`authority.pem` is the credential file's second certificate copied out; `--cert` and `--key` can both name the
credential file itself.)

## 4. Credential file

One PEM file, from the server's operator, which the client stores privately. Layout:

1. A few lines of readable text: `Credential: <16 hex digits>`, `Expires: <RFC 3339>`, `Authority: <name> (SHA-256
   <hex>)`, and when the server was configured, `Server names:` and `Port:`. Informative only; PEM parsers skip it.
2. `-----BEGIN CERTIFICATE-----`: the **client certificate** (ECDSA P-256, extended key usage client authentication,
   subject `e-AmuseLink client <ID>`).
3. `-----BEGIN CERTIFICATE-----`: the **authority certificate**, the only trust anchor for the server.
4. `-----BEGIN PRIVATE KEY-----`: the client's private key, unencrypted PKCS#8.

Parsing rule: the first CERTIFICATE block is the client's, the second the authority's, the PRIVATE KEY block the key.
A client may show the readable lines (ID, expiry, server names) to help the user; it must never show the key.

Storage: keep the file where only the user's account can read it (owner-only permissions on Linux; the user's
profile, or protected with DPAPI, on Windows). Do not copy it into logs, crash reports, screenshots or shared
settings files. A client may import it into a platform key store instead and then delete its copy, if the user
agrees.

## 5. Connection lifecycle and failures

- **Connections:** one per request is correct (the games' HTTP/1.0 closes after each answer). HTTP/1.1 keep-alive is
  allowed; the server closes idle connections after 60 seconds. At most 64 connections are open on a server at once
  across all clients, so a client should keep few: one or two per cabinet.
- **Timeouts the server applies:** handshake and request headers 10 s; request body 30 s; sending the answer 2 min
  (update files); idle 60 s. Suggested client timeouts: connect and handshake 10 s, answer 30 s for game requests,
  longer for update files.
- **Retries:** never resend a request automatically after it has been sent. A result submission (`gameend` and the
  like) whose answer was lost may or may not have been saved: the server commits it in one transaction and keeps it,
  or rolls it back whole if the connection was lost before the commit, but it cannot tell a repeat from a new
  submission. Resending can duplicate a score. Report the failure to the cabinet as the original network failure
  would be, and let the game decide. A request that failed before it was sent (connection refused, handshake failure)
  may be retried.
- **Answers to handle:**

  | Outcome | Meaning | Client action |
  |---|---|---|
  | TLS handshake fails, server certificate not trusted or wrong name | wrong server, wrong host name, or interception | do not connect; tell the user the server could not be verified |
  | TLS handshake fails, bad certificate alert | credential revoked, expired, not issued by this server, or missing | tell the user to ask the operator for a new credential |
  | HTTP 403 (with `Connection: close`) | credential revoked, or expired, while the connection was open | close; as above |
  | HTTP 404 | a path the server does not serve remotely | pass the failure to the cabinet |
  | Connection closed before any answer, while the server stops | the server closes connections that have not sent a request yet when it shuts down | the request was not received; it may be sent again later |
  | HTTP 429 / 503 | over the credential's rate (bursts of 120, then 20 per second) or concurrency (8) limit | back off; do not resend result submissions |
  | HTTP 400 / 413 | malformed or oversized request | pass the failure to the cabinet |
  | HTTP 500 | a game call failed on the server | pass the failure to the cabinet |

- **Expiry:** a credential stops working at its `Expires` time; a client may warn the user ahead of it using that
  line. Renewal is a new credential file from the operator; nothing is renewed automatically.
- **Revocation:** takes effect at once on the server, for new connections, resumed TLS sessions and the next request
  on open connections. A request the server was already serving completes. There is nothing for the client to check
  beforehand.
- **TLS session resumption** is allowed and saves a handshake's cost; the server checks the credential again on every
  resumed session and every request.

## 6. What a credential does and does not establish

It establishes that the connection comes from a holder of a credential this server issued and has not revoked, and
that the client is talking to that server. It does not identify a cabinet or a player, does not prove that a cabinet
is original or that results are genuine, and does not protect the client's own computer. Player identity is still the
card number and, where the game uses one, the PIN, as in the original protocol; no global player accounts exist.

## 7. Limitations

- No ArcadeDuck integration exists; this specification is the contract for building one.
- No automatic enrollment: the operator issues the file and the user installs it.
- No server-side deduplication of results (§5).
- Tested on loopback only (Windows, Linux); not yet over the internet, through NAT, over IPv6, or with Schannel.
- The contract here is the S5 review version. Changes to it would be recorded in this file and in e-AmuseLink's
  reports; nothing in it depends on a particular server address.
- Original cabinets cannot use this listener (see `docs/REMOTE.md`, "Original cabinets").
