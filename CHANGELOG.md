# Changelog

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow [Semantic Versioning](https://semver.org/). Before v1.0 the Go API and the configuration may change between minor versions.

## [Unreleased]

### Added
- Go API, for transport bindings: `Server.ObservationIdentity` returns the identity of the client that an observation was started on, and `Identity.SameSecurity` reports whether a peer may notify for that client (#998).
- A limit on peers without a registration, per CoAP listener on UDP and DTLS: 100,000 by default, `-max-unregistered-peers` in `lwm2md`, `coap.WithMaxUnregisteredPeers` in Go. Before, requests from many (forged) addresses could take memory without limit. At the limit the longest idle one is closed to admit a new one; registered devices do not count and are never closed for it. The Bootstrap-Server and the firmware server keep at most 10,000 addresses per plain UDP listener (`MaxPeers` in Go). See `doc/config.md` (#997).
- A setting for how many Registers can be in the admission service, `Authorize` or the registration store at the same time: `-max-concurrent-admissions` in `lwm2md`, `Config.MaxConcurrentAdmissions` in Go. The default is 64, which was the fixed limit before. Further Registers wait, and get 5.03 after 60 s; before, they waited without a limit. See `doc/config.md` (#1010).
- Go API: `Executor.Resume` delivers a stored operation that an earlier `Submit` may have left behind, and `operations.ErrStore` marks a `Submit` that failed because of a store (#1031).
- Go API: `postgres.DB.BeginShutdown` keeps a shutdown short when PostgreSQL does not answer, and `oscore.Responder.PutContext` is `Put` with a context that was derived before (#1054).
- Go API: `Server.AwakeChecked` is `Awake` with the error of a registration store that fails (#1031).
- Go API, for transport bindings: a `server.Peer` that implements `RegistrationPeer` is told when `Server.Registered` changes for it (#997).

### Changed
- All Go modules are updated. pgx now parses PostgreSQL URLs as libpq does: a `+` in a query value is a plus sign, not a space. Write a space as `%20`. In a `key=value` DSN a backslash must be doubled. `sslmode=verify-ca` without a root certificate now also checks the host name.
- At most 8192 DTLS or TLS handshakes can be unfinished per listener; at the limit the oldest is cancelled. v0.1.0 had no limit. In `lwm2md`, set it with `-max-pending-handshakes`.
- A device connected over CoAP on UDP or DTLS uses one goroutine less (#1003).
- Go API: `postgres.OpenDB` and `postgres.Open` limit their pool to 20 connections (`postgres.DefaultMaxConns`); `DB.SetMaxConns` changes it. `Devices.ReplayDeviceCreate` needs at least 2 (#984).
- Go API: calls to the PostgreSQL stores fail when a step takes longer than 10 s (`postgres.DefaultCallTimeout`); `DB.SetCallTimeout` changes it. The error matches `context.DeadlineExceeded` where the method returns the cause (#1031).
- The body of a device create with an `Idempotency-Key` and of a credential write is limited to 1 MiB (413 `payload_too_large`) and must arrive within 30 s (#1030).

### Fixed
- CoAP over UDP and DTLS (#982): a Reset fails our request at once, a CoAP ping gets a Reset, a malformed datagram no longer closes the peer's connection, and a peer with a full receive queue no longer blocks the others.
- CoAP over UDP and DTLS (#982): requests are retransmitted after 2-3 s with exponential back-off, a repeated final Block1 block gets the original response, and the remaining blocks of a notification larger than one block are fetched (see *Known limits*).
- Plain UDP, with and without OSCORE: a notification that is the first message from a new source address (the device's NAT mapping changed) is still delivered after the go-coap upgrade (#995).
- A notification is accepted only with the security of its observation: from the same DTLS or TLS identity, protected with the same OSCORE context, or NoSec for a NoSec observation. Before, whoever knew the token of an observation could notify over another transport or DTLS session. Over UDP, DTLS, SMS, NIDD and LoRaWAN such a notification now gets a Reset; an unprotected one that may be a forgery of an OSCORE device's is dropped without a Reset, and TCP and WebSockets, which have no Reset, drop it too. A device that renews its X.509 certificate must register again before it notifies: the new certificate is another identity, and a notification with it gets a Reset, which ends the observation at the device (#998).
- A device registered with OSCORE, over plain UDP or DTLS, stays reachable while it is silent. Its connection was closed after about 16 s without traffic, and requests to it then failed with `EOF` until it sent something (#1005).
- A Register that waits for a slow admission service, `Authorize` callback or registration store no longer blocks Updates and De-registers of other devices (#1010).
- When two endpoints are registered on one connection, it stays open until both registrations have ended, not only the first. A device whose Register waits longer than 16 s for a slow store is no longer disconnected meanwhile (#997).
- `lwm2md` opens at most 20 PostgreSQL connections for its stores, besides those for admission; set it with `-postgres-max-conns`. Further work waits for a free connection. Before there was no limit, so when many devices registered at once PostgreSQL refused connections (`too many clients already`) and some devices got 5.03 (#984).
- When PostgreSQL connections died silently (a failover, or a firewall that drops them), credential lookups and registrations waited for many minutes. Every wait for PostgreSQL now ends after 10 s, set with `-postgres-call-timeout`; the device or API client gets an error and can retry, and lost connections are replaced (#1031).
- Device creates with an `Idempotency-Key` that never sent their body blocked those of all tenants. The body is now read before the store is used. Credential writes no longer lock the tenant's devices while they wait for their body (#1030).
- A device create with an `Idempotency-Key` answers 500 when the store fails, not an empty 200 (#1032).
- A 5xx answer to a create with an `Idempotency-Key` is no longer kept for 24 h, so a retry with the same key runs again and can succeed. This applies to devices, operations and trust anchors, with every store. While the server runs, a retried operation create never adds a second operation; the keys of operations are in memory, so after a restart it can (#1031).
- `?wait=N` on an operation returns the operation as last known when the store fails during the wait (#1031).
- An operation for a connected device is sent once the registration store answers again. After a failed lookup it stayed `queued` until the device's next message, or was dropped with `whenOffline: reject` (#1031).
- An operation whose create got no answer from the store in time is delivered or expires as usual if it was stored after all, also for jobs. Before, it could stay `queued`, or be sent long after its `ttlSeconds` (#1031).
- The result of an operation is stored once the store works again. Before, the operation stayed `sent` when the store failed while the device answered. If the store does not confirm that an operation is about to be sent, nothing is sent and it ends as `timeout`. While results wait, the log gets one summary every 30 s; results still waiting at shutdown are lost, and the log says how many (#1031).
- A store that fails is no longer reported as a client error: a composite write with a `format` got 400, which was kept for the `Idempotency-Key`; `GET` and `DELETE` of a registration and `GET` of a device's model or credential got 404; API keys in PostgreSQL or SQLite got 401, now 503. Applying a device profile left out devices, and a job failed its task; now the first answers 500 and the second tries again (#1031).
- Creating or listing a device's operations answers 500, not 404 `device_not_found`, when the store cannot look up the device (#1031).
- A Send whose values cannot be stored is answered with 5.03, not 2.04, over every transport, so the device knows that it has to keep them. Before, the values were lost without the device knowing. Whether it sends them again is up to the device: Zephyr's client reports the failure to the application and does not retry by itself. Values stored before the failure are stored again with a resend, so a time series can hold a point twice. Each failed Send is logged in one line. In Go, `Config.OnSendPersist` now runs before the answer, and no `SendReceived` event follows when it fails (#1055).
- A notification that cannot be stored is no longer acknowledged when the admission hook is on, nor over SMS, NIDD and LoRaWAN without OSCORE, so the device retransmits a confirmable one (#1055).
- NaN and infinite values, which a time series cannot hold, no longer count as a storage failure. They are still in the event and the device state (#1055).
- More store failures are no longer reported as something that is not there (#1039). These now answer 500: reading, changing or deleting a credential when the OSCORE credentials cannot be read, also in the Leshan-compatible API; all trust anchor requests; a create with an `Idempotency-Key` for trust anchors and webhooks; generating a bootstrap PSK; creating an observation; and reading or listing devices, which showed registered devices as `offline` or `never-seen`. A job that applies a profile tries again when the observations cannot be stored. An Update or De-register over MQTT gets 503, not 404. Go API: stores can report these failures with `store.CheckedOSCORECredentials`, `store.CheckedWebhookReplay` and `apiv1.CheckedTrustAnchorStore`.
- When the store answers reads but refuses changes (a PostgreSQL server that became read-only), sending an operation is tried again after growing waits of up to 2 s per device. It was tried and logged every 50 ms per device. All failed store calls for operations now share one log line per 30 s, with the number of failures (#1053).
- A slow store call for the operations of one device no longer delays the operations of other devices, nor their `?wait`. A `?wait` now asks the store after 1 ms and then ever less often, up to every 25 ms; it was every millisecond (#1038).
- When PostgreSQL does not answer, each device gets 5.03 after about `-postgres-call-timeout`. Before, all devices waited behind each other for the OSCORE credential lookup, which plain requests need too, and most got no answer. `lwm2md` now also stops during such an outage, within about twice that time; it took over a minute (#1054).
- An unprotected Register for a device with an OSCORE credential could be accepted at the moment the credential was replaced. It is now refused (#1074).
- Go API: a Bootstrap-Server whose `Config.Security` store failed could send the bootstrap configuration, with its keys, to an unprotected client in the name of a device with a credential. It now answers 5.00 (#1074). `lwm2md` keeps these credentials in memory and was not affected.
- A device with an OSCORE credential could still register, update and send values without OSCORE over MQTT, HTTP, NIDD, LoRaWAN and secured SMS. These bindings now refuse its unprotected messages, also on a registration made before it got the credential: 4.01 (HTTP 401; MQTT 403 for Register and 400 for the rest), or 5.03 (503) when the credential cannot be looked up. MQTT, HTTP, NIDD and LoRaWAN cannot carry OSCORE, so such a device can no longer use them. In `lwm2md` this concerned MQTT (`-mqtt-broker`). A credential that is added while such a message is handled counts too, and a Register in progress leaves no registration behind. In Go, the server now checks this for every `server.Peer` that is not a `CredentialPeer`; other bindings can also use `Server.UnprotectedRequest` and `Server.RefuseUnprotected` (#1081).
- Go API: a Bootstrap-Server could send the bootstrap configuration, with its keys, to an unprotected peer in the name of a device with an OSCORE context, over MQTT and with `StartServerInitiated`. Both now refuse it. `lwm2md` does not serve bootstrap over MQTT (#1083).
- A failed credential lookup in the SQLite store no longer counts as "no credential": the device gets 5.03, or 5.00 from a Bootstrap-Server that uses this store. In Go, `OSCORE.Put` of the Bootstrap-Server now fails when it cannot look up the device's PSK to compare with (#1082).
- Once a device has a credential, messages that are not protected with it are refused on every registration, also one made before. A device that registered without security could go on with Update, Send, De-register and notifications after it got its first PSK, X.509 or OSCORE credential; now these get 4.01, or 5.03 when the credential cannot be looked up, and such notifications are not delivered. Adding a credential through an API also ends the registration, so the device must register again (#1080).
- A Register in progress while the credential of its device is added, replaced or deleted no longer leaves a registration behind (#1079). If it replaced an older registration, that one ends too.
- A device with OSCORE and a PSK or X.509 credential could register, and bootstrap, over DTLS without OSCORE by leaving out `ep`. It now gets 4.01 (#1084).
- Deleting a device through `/v1/devices` closes its DTLS-PSK sessions. An old session could be used again when a device with the same PSK identity was created later (#1080).
- Go API, for transport bindings: a `server.Peer` that knows credentials outside the `SecurityStore` implements `CredentialPeer`, and the server asks it about each message. `coap.RevokingSecurityStore.Change` closes the sessions of a PSK that is changed in the underlying store (#1080).
- The blocks of an unfinished block-wise request are dropped with their connection, not after 247 s (#997).

### Known limits
- A notification larger than one block (CoAP over UDP and DTLS) is acknowledged before the other blocks are fetched, because a device may not answer requests until its notification is acknowledged. If fetching or storing it then fails, that value is lost and the failure is logged. A newer notification, or the end of the observation, ends the fetch, so a value that changes faster than it can be fetched arrives only once it settles. Notifications that fit in one block are still acknowledged only after they are stored.
- A notification that cannot be stored is still lost over MQTT, over TCP, and with OSCORE over SMS, NIDD and LoRaWAN. So is one that arrives while its observation is being set up. Only the log shows it (#1055).
- Block-wise OSCORE notifications are not supported: the other blocks are not fetched, and a notification with an inner Block2 option is delivered with its first block only.

## [0.1.0] - 2026-12-30

First tagged release: an LwM2M 1.2.2 Server and Bootstrap-Server in Go that also serves 1.0 and 1.1 clients.

### Added

**Spec coverage**
- 273 requirements from LwM2M 1.0.2, 1.1.1 and 1.2.2 (Core and Transport) are tracked in `spec/`: 266 proven by tests, 4 informative (nothing to implement), 3 not supported, 0 pending. `TestSpecCoverage` enforces this.

**Interop with software clients**
- Zephyr's LwM2M interop suite passes 66/66, unchanged, against `lwm2md`.
- Anjay 3.15, Anjay Lite 3.0.2 and Wakaama pass in CI. What each client covers is in `interop/peers/README.md`.

**Server and Bootstrap-Server**
- Registration, Device Management (including Composite operations), Observe/Notify, Send, queue mode and access control.
- Client-initiated and server-initiated bootstrap, and Bootstrap-Pack.
- Firmware update by push and pull, and gateway objects (/25, /26).
- Content formats: text, opaque, TLV, CBOR, SenML JSON/CBOR, SenML-ETCH, OMA JSON and LwM2M CBOR.

**Transports**
- In `lwm2md`: CoAP over UDP, DTLS 1.2 and 1.3, plain TCP, and MQTT.
- As Go packages only, without an `lwm2md` setting: TLS over TCP, WebSockets, HTTP, SMS, NIDD and LoRaWAN.
- TLS over TCP, WebSockets, OSCORE, EST, DTLS 1.3, MQTT, HTTP, SMS, NIDD, LoRaWAN and the gateway objects are tested only against this repository's own test client.

**Security**
- PSK and X.509 over DTLS 1.2 and 1.3, with Connection ID; X.509 over TLS on TCP.
- OSCORE, EST and COSE.

**APIs**
- Native `/v1` API with API keys or JWT, operations, events over SSE and webhooks. Implementation status is in `doc/API.md`.
- Leshan-compatible REST API.

**Storage**
- Memory (default), SQLite and PostgreSQL.

**Tools**
- `lwm2m-client`, a simulated sensor: `go run github.com/fiumaralabs/lwm2m/cmd/lwm2m-client@latest`.

### Off by default

- **Durable storage.** Set `-store` for devices and operations. Registrations also need `-registration-store`; they stay in memory otherwise.
- **Admission hook.** `-admission-url` asks an external HTTPS service before a new authenticated device may register. It needs SQLite or PostgreSQL for both stores.
- **CoAP over TCP** (`-tcp`), **MQTT** (`-mqtt-broker`), **firmware file server** (`-fw-dir`) and **JWT** (`-jwt-*`).
- **Native API access.** `/v1` needs an API key or a JWT; only `/v1/openapi.json` is public. With the default memory store and neither `-api-keys` nor JWT configured, nobody has access. With SQLite or PostgreSQL, keys created through `/v1/api-keys` are stored in the database and keep working after a restart, also without `-api-keys`. To close access, revoke them with `DELETE /v1/api-keys/{id}`.

### Known limits

- **Little testing on real devices so far.** Tested on one nRF9151 DK (nRF Connect SDK v3.4.3, modem firmware 2.0.4) over LTE-M against the public demo server running v0.1.0 (cf090a2): NoSec and DTLS-PSK registration, Observe/Notify and queue-mode wake. Bootstrap and firmware updates are untested on hardware. Details and open checks are in [#951](https://github.com/fiumaralabs/lwm2m/issues/951).
- **Raw public keys (RPK) are not supported**, because pion/dtls has no RFC 7250. RPK is optional for a 1.2 Server, but 1.1.1 requires it for a Server, and 1.1 and 1.2 require it for a Bootstrap-Server. Those are gaps against the spec (SEC-03, SEC-09, BS-10).
- **TLS over TCP works with certificates only.** PSK over TCP is not supported and not planned, because Go's `crypto/tls` has no PSK ([#952](https://github.com/fiumaralabs/lwm2m/issues/952)). PSK works over DTLS 1.2 and 1.3.
- **DTLS 1.3 with both a PSK and a certificate:** if the server does not know the PSK identity, the handshake fails instead of falling back to the certificate ([#968](https://github.com/fiumaralabs/lwm2m/issues/968)).
- **After a failed firmware content read** (for example during a database outage), creating tenants and downloading firmware can hang until `lwm2md` restarts ([#966](https://github.com/fiumaralabs/lwm2m/issues/966)).
- **DTLS session resumption is off**, with no setting to enable it on the Server and Bootstrap-Server listeners. Clients do a full handshake when they reconnect ([#474](https://github.com/fiumaralabs/lwm2m/issues/474), [#523](https://github.com/fiumaralabs/lwm2m/issues/523)). Connection ID is not affected.
- **The Leshan-compatible REST API has no authentication** and listens on `:8080` and `:8081` by default. Keep it on a trusted network or disable it with `-http ""` and `-bs-http ""`. `-http ""` also disables `/v1`.
- **Bootstrap-Server PSKs are lost on restart**, even with `-store`. Set them again through the bootstrap REST API (`:8081`) after each restart. Credentials set through `/v1/devices/{ep}/bootstrap/credentials` are stored, but the Bootstrap-Server does not use them.
- **`lwm2md` exits if PostgreSQL is unreachable at startup.** A running daemon survives outages.
- **One daemon per database.** Running several nodes together is not supported.
- `lwm2md backup` works with SQLite only; use `pg_dump` for PostgreSQL.

More limits are in [ROADMAP.md](ROADMAP.md#feature-gaps-and-known-limits-p1).

### Fixed

- The PostgreSQL admission connection pool is capped at 10 connections; change it with `-admission-postgres-max-conns` ([#958](https://github.com/fiumaralabs/lwm2m/issues/958)).
- A running `lwm2md` no longer crashes when PostgreSQL becomes unreachable. Devices get 5.03 and can retry ([#959](https://github.com/fiumaralabs/lwm2m/issues/959)).

### Security

- pion/dtls v4.0.4 and v3.1.14, and Go 1.26.12. The previous pion version did not check the client's Finished message in a DTLS 1.2 handshake ([#960](https://github.com/fiumaralabs/lwm2m/issues/960)).
- pgx v5.9.2 and golang.org/x/text v0.41.0, which fix GO-2026-5004, GO-2026-5970 and GO-2026-6629 ([#965](https://github.com/fiumaralabs/lwm2m/issues/965)).

[0.1.0]: https://github.com/fiumaralabs/lwm2m/releases/tag/v0.1.0
