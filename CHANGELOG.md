# Changelog

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow [Semantic Versioning](https://semver.org/). Before v1.0 the Go API and the configuration may change between minor versions.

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
- OSCORE, EST, DTLS 1.3, MQTT, HTTP, SMS, NIDD, LoRaWAN and the gateway objects are tested only against this repository's own test client.

**Security**
- PSK and X.509 over DTLS 1.2, with Connection ID; X.509 over DTLS 1.3 and over TLS on TCP.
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
- **Native API access.** Without `-api-keys` or JWT, `/v1` denies all requests.

### Known limits

- **Little testing on real devices so far.** Tested on one nRF9151 DK (nRF Connect SDK v3.4.3, modem firmware 2.0.4) over LTE-M against the public demo server: NoSec and DTLS-PSK registration, Observe/Notify and queue-mode wake passed. Bootstrap and firmware pull over Block2 have not been run on hardware yet. Details and open checks are in [#951](https://github.com/fiumaralabs/lwm2m/issues/951).
- **Raw public keys (RPK) are not supported**, because pion/dtls has no RFC 7250. RPK is optional for a 1.2 Server, but 1.1.1 requires it for a Server, and 1.1 and 1.2 require it for a Bootstrap-Server. Those are gaps against the spec (SEC-03, SEC-09, BS-10).
- **TLS-PSK over TCP is not supported**; TLS over TCP needs certificates ([#952](https://github.com/fiumaralabs/lwm2m/issues/952)).
- **PSK works over DTLS 1.2 only**, not DTLS 1.3.
- **DTLS session resumption is off**, with no setting to enable it on the Server and Bootstrap-Server listeners. Clients do a full handshake when they reconnect ([#474](https://github.com/fiumaralabs/lwm2m/issues/474), [#523](https://github.com/fiumaralabs/lwm2m/issues/523)). Connection ID is not affected.
- **The Leshan-compatible REST API has no authentication** and listens on `:8080` and `:8081` by default. Keep it on a trusted network or disable it with `-http ""` and `-bs-http ""`. `-http ""` also disables `/v1`.
- **One daemon per database.** Running several nodes together is not supported.
- `lwm2md backup` works with SQLite only; use `pg_dump` for PostgreSQL.

More limits are in [ROADMAP.md](ROADMAP.md#feature-gaps-and-known-limits-p1).

### Fixed

- Fix: PostgreSQL admission pool cap (#958)
- Fix: no panic when PostgreSQL is unreachable (#959)

### Security

- Security: pion/dtls v4.0.4 + v3.1.14, Go 1.26.12 (#960)

[0.1.0]: https://github.com/fiumaralabs/lwm2m/releases/tag/v0.1.0
