# lwm2md configuration

Pass `-config` a JSON file to configure the daemon:

```sh
lwm2md -config ./lwm2md.json -http :8088
```

For example:

```json
{
  "coap": ":5683",
  "coaps": ":5684",
  "tcp": "",
  "http": ":8080",
  "metrics": true,
  "timeseries": true,
  "store": "memory",
  "prefix": "/api",
  "api-keys": "",
  "bs-coap": ":5783",
  "bs-coaps": ":5784",
  "bs-http": ":8081",
  "cid": 6,
  "block-size": 512,
  "fw-dir": "",
  "fw-coap": ":5693",
  "fw-coaps": ":5694",
  "v": false
}
```

Keys match the flag names without the leading `-`. Omitted keys retain their built-in defaults. Explicit command-line flags override file values, even when the flag value equals the default. In the command above, `-http :8088` overrides the file's `http` value. Use JSON strings for addresses and paths, booleans for switches, and integers for `cid`, `block-size`, `max-pending-handshakes`, `max-unregistered-peers`, `max-concurrent-admissions`, `event-log-max-events`, `event-log-max-bytes`, `postgres-max-conns` and `admission-postgres-max-conns`. Durations such as `postgres-call-timeout` are strings (`"10s"`). Unknown keys, incorrect types, unreadable files, and extra JSON values stop startup with an error. Run `lwm2md -h` for flag descriptions and defaults.

For SQLite and PostgreSQL store configuration and backup guidance, see [Self-hosting `lwm2md`](SELF-HOSTING.md).

The `api-keys` setting is a path to a separate key file, not the keys themselves. Protect that file appropriately.

`block-size` sets the device-management CoAP block-wise transfer size in bytes for UDP, DTLS and TCP. It defaults to 512 and must be a power of two from 16 to 1024. It is also available as `-block-size`. The separate bootstrap and firmware file servers retain their own block-wise settings.

`max-pending-handshakes` limits the DTLS handshakes that can be unfinished at the same time. It applies to each DTLS listener separately (device management, bootstrap and firmware), defaults to 8192 and must be positive. It is also available as `-max-pending-handshakes`. Connections that have finished their handshake do not count and are not limited.

At the limit, the oldest unfinished handshake is cancelled to admit a new one, and that device has to try again. This matters when a large fleet reconnects at once, for example after a server restart. If a handshake takes 10 s on a slow link, 8192 admits about 800 devices per second. Raise the limit if devices keep failing to reconnect and the output shows `too many pending handshakes`. The limit also bounds the memory that a flood of handshakes from forged addresses can take: about 55 KB each, so about 450 MB per listener at the default limit. `lwm2md` has three DTLS listeners (device management, bootstrap and, when enabled, firmware), so the worst case is about 1.4 GB in total. Lower the limit on a small server. A handshake that does not finish within 30 s is always dropped.

`max-unregistered-peers` limits the peers without a registration: source addresses over plain UDP, and sessions with a finished handshake over DTLS. It applies to each device-management CoAP listener separately (`coap` and `coaps`), defaults to 100000 and must be positive. It is also available as `-max-unregistered-peers`.

- **Registered devices do not count and are never closed for it**, with or without OSCORE, however long they are silent. There is no limit on them.
- **At the limit** the longest idle peer without a registration is closed to admit a new address, so a device can still register while someone floods the server from forged addresses. A peer whose request is being handled, or that has a request from the server in flight, is not closed. If none can be closed, the new address gets no answer; its device sends the request again. The log says at most once a minute that the limit is reached.
- **Below the limit** a peer without a registration is closed after 16 to 20 s of silence. This time is not shorter, because a closed peer's message IDs are forgotten, and a repeated request is then handled again.
- **Memory:** a peer on plain UDP holds about 21 KB and two goroutines, so a flood can take about 2 GB at the default limit. A DTLS session holds more, but takes valid credentials. Lower the limit on a small server: it only has to hold the devices that are registering at the same moment.

`max-concurrent-admissions` limits the Registers that are handled by the admission service or the registration store at the same time, over all bindings together. It defaults to 64 and must be positive. It is also available as `-max-concurrent-admissions`. It also applies without an admission service and to devices that are already admitted.

- **At the limit** further Registers wait for their turn. One that has waited 60 s since it arrived is answered with 5.03, so the device can retry. Updates, De-registers, Sends and notifications of other devices do not wait.
- **Choosing a value:** keep it below the number of simultaneous calls that the admission service accepts. New devices register at most at this limit divided by the time of one decision: with 64 and a service that answers in 1 s, 64 per second. If more than 60 s of Registers queue up (3840 in this example), the later ones get 5.03. Raise the limit if the service is slow but can take more calls.
- **Restart of a large fleet:** devices that are already admitted wait for their turn too. If so many reconnect at the same moment that the store needs more than 60 s for them, the last ones get 5.03 and have to retry. A higher limit can help if no admission service has to be protected.
- **The number of waiting Registers has no limit of its own**, only the 60 s. Each one is a connected device with a request in progress.

`udp-transport` selects what serves `coap`: `gocoap` (the default) or `lean`. It is also available as `-udp-transport`. It does not change DTLS, TCP, the Bootstrap-Server or the firmware server.

**`lean` is unfinished. Use it for benchmarks, not for devices you depend on.** It serves Register, Update, De-register and Send without a goroutine per device. On `coap` these do not work with it yet:

- **Requests to devices**, such as Read, Write, Execute and Observe: they fail at once.
- **Notifications:** they get no answer, so a device sends a confirmable one again and then drops the observation.
- **Block-wise requests**, such as a Register whose object list takes more than one block: 4.02. Such a device cannot register.
- **OSCORE:** a protected request gets 4.02. An endpoint with OSCORE credentials gets 4.01 without OSCORE, so it cannot register on `coap` at all.

On Linux, `lean` opens one socket per CPU on the same port. If that port is taken it does not start, but two daemons that start at the same moment can both succeed, and each then gets part of the traffic. Messages it drops for lack of room are counted in `lwm2m_coap_udp_refused_total`, see [metrics](metrics.md). To go back, restart with `gocoap`; devices register again as after any restart.

The Bootstrap-Server and the firmware server have their own limit, which is not a setting of `lwm2md`: 10,000 addresses per plain UDP listener. Their clients never register, so all of them count. At the limit an address that has been silent for a second is closed to admit a new one, unless a request to it is in flight, as during a bootstrap session. A firmware download continues with its next block. Their DTLS sessions are not limited, because they take valid credentials; they are closed after 16 to 20 s of silence.

## Stores

`store` selects `memory` (the default), `sqlite:<path>`, or `postgres:<dsn>` for device metadata and operations. PostgreSQL connection strings can contain credentials; protect the configuration file and avoid exposing the DSN in logs or shell history.

Registrations default to memory even when a durable device store is selected. Use `-registration-store=sqlite` with `-store=sqlite:<path>`, or `-registration-store=postgres` with `-store=postgres:<dsn>`, to retain registrations across daemon restarts. The registration store is selected by flag only; it is not a JSON configuration key. Admission requires the matching durable registration store.

### PostgreSQL connections

`postgres-max-conns` limits the connections that `lwm2md` opens to PostgreSQL for everything except admission. It defaults to `20` and must be at least `2`. It is also available as `-postgres-max-conns`.

- **At the limit**, further work waits for a free connection, at most for `postgres-call-timeout`. In a large burst a device may send its request again before it gets an answer.
- **Leave room on the server.** The sum of `postgres-max-conns`, `admission-postgres-max-conns` (when admission is on) and the connections of other clients must stay below PostgreSQL's `max_connections`, which is 100 by default with 3 reserved for superusers. Otherwise PostgreSQL refuses connections with `too many clients already`, and devices get 5.03.
- **Do not put `pool_max_conns` in the DSN.** `lwm2md` does not read it, and PostgreSQL refuses it as an unknown parameter.

`postgres-call-timeout` limits how long `lwm2md` waits for PostgreSQL, for all stores including admission. It defaults to `10s` and must be at least `1s`. It is also available as `-postgres-call-timeout`; in the JSON file it is a string such as `"10s"`.

- **What it covers:** each step of a store call, which is the wait for a free connection together with the first answer, and then every further statement or row. Work that makes progress can take longer in total. Statements that carry firmware content get one second more per MiB. Migrations at startup have no limit.
- **When it is reached**, the call fails and its connection is closed. A DTLS handshake fails, a Register, Update or De-register gets 5.03, and an API request gets a 5xx, so the client can retry, also with the same `Idempotency-Key`. Registrations in PostgreSQL are written one at a time, and one that has waited this long for its turn also gets 5.03. One request can make several calls, so its answer can take a few times this limit.
- **Lost connections** (a failover, or a firewall that forgets them) are replaced without a restart. A connection that was idle for more than a second is checked before it is used, for at most a fifth of the limit. TCP keepalive closes a lost idle connection after about 30 s on both sides. Connections are also replaced after 30 minutes, or 5 minutes without use.
- **At shutdown** work in progress is finished as usual. Once one call reaches the limit, all others fail at once, so that `lwm2md` also stops within about twice the limit when PostgreSQL does not answer.
- **Choosing a value:** raise it if single statements on a large database take longer, for example the first `events` read after the retention was shortened. Lower it to let devices retry sooner.

### In-memory event log

With the `memory` store, the [event history](API.md#16-events) is held in memory and capped per tenant, in addition to the tenant's `events.retentionDays`:

| Key | Default | Meaning |
|---|---|---|
| `event-log-max-events` | `100000` | Maximum number of events |
| `event-log-max-bytes` | `67108864` (64 MiB) | Approximate maximum memory: payloads plus an estimated overhead per event |

Whichever limit is reached first drops the oldest events. Both must be positive, and both are also available as flags. A large fleet can reach them long before the retention ends: at about 1 KB per event, 64 MiB holds roughly 60,000 events. A reader that resumes from a dropped event gets `event: reset`, then the events that are left ([API](API.md#163-server-sent-events)). Raise the limits to keep more history, or use SQLite or PostgreSQL, whose event history is limited by the retention only and ignores these settings.

## Logging

`log-format` selects `text` (default) or `json`. `log-level` selects `debug`, `info` (default), `warn`, or `error`. Both settings are available as flags and JSON configuration keys. For example, `-log-format=json -log-level=debug` writes structured logs to standard error. Invalid values stop startup.

Each completed native `/v1` request emits an info-level `http access` record with `request_id`, `method`, `route`, `status`, and `duration_ms`. Authenticated requests also include `tenant_id`. The route is the request path when no route pattern is available; query strings, request bodies and authorization headers are not logged. Streaming requests are logged when they finish.

The default text and info settings retain the existing log format. With another setting, standard-library `log` messages are treated as info, including messages emitted by `log.Fatal`. Choosing `warn` or `error` therefore suppresses those messages even when the daemon exits. Library `slog` messages use their own levels. The `-v` flag still controls registration and notification event messages.

## JWT bearer authentication

JWT authentication is off when all JWT settings are unset. Configure `jwt-issuer`, `jwt-audience`, `jwt-tenant-claim` and `jwt-roles-claim`, plus exactly one of `jwt-jwks-url` or `jwt-jwks-file`. The file contains a public JWKS and is read at startup; the URL is fetched by the validator. Set `jwt-role-scopes` to a JSON object encoded as a string, for example `"{\"reader\":[\"devices:read\"]}"`. Each role maps to an array of API scopes. These settings are also flags with a leading `-`; explicit flags override the corresponding JSON settings. Invalid configuration stops startup. API keys remain available alongside JWTs. Protect bearer credentials with HTTPS.

## MQTT broker trust

`mqtt-broker` enables the MQTT binding (for example `mqtts://broker.example:8883`); `mqtt-prefix` selects its topic prefix. `mqtt-trust-broker-acl` defaults to false. When false, MQTT peers are NoSec, even when the broker uses authentication.

Only enable `mqtt-trust-broker-acl` if the broker authenticates each publisher and enforces that only principal P can publish on `{prefix}/lwm2m/rd/P`, except for the trusted server itself. Protect the broker connection against impersonation, restrict administrative and server credentials, and remove any retained messages published before these ACLs were enforced. The server sees only the topic, not the publisher's credentials: it infers P from the topic under this operator-supplied guarantee. A misconfigured broker lets a publisher impersonate another endpoint, including one with other credentials. Endpoint topics must have a single nonempty final level. This option does not implement broker attestation.

## Device-facing server information

`advertise-coap` and `advertise-coaps` optionally set the device-reachable URIs reported in `/v1/info`, for example `coap://devices.example.com:5683` and `coaps://devices.example.com:5684`. They are also available as flags. Choose addresses reachable by your devices, including any externally mapped ports. The daemon never derives advertised URIs from its bind addresses, and omits a URI when its corresponding listener is disabled. With no advertised URIs, `endpoints` is empty.

`server-certificate` optionally names a file containing only the public PEM certificate chain to return as `serverCertificate` in `/v1/info`. Never include a private key in this file. Invalid or mixed files stop startup. With no file configured, the field is omitted. By itself, this setting does not configure a DTLS certificate.

`server-key` optionally names a separate PEM private key file. When set together with `server-certificate`, the pair configures the DTLS listener's server certificate. The key must match the certificate; a missing certificate, invalid pair, or unreadable file stops startup. Protect the private key file. Certificate-mode client authentication additionally requires an enabled EST issuer configuration and an authorized endpoint; configuring the server pair alone does not grant client access.

## Admission configuration

Admission is off by default. `admission-url` enables it and requires `store` to be `sqlite:<path>` with `-registration-store=sqlite`, or `postgres:<dsn>` with `-registration-store=postgres`. The URL must be HTTPS with the path `/v1/admission-decisions`. `admission-timeout` defaults to `5s` and must be positive and no more than `30s`. `admission-request-key-ref` and `admission-response-key-ref` must name distinct environment variables containing the respective signing keys; do not put key values in the JSON configuration. These names also work as flags with a leading `-`.

With PostgreSQL, admission uses its own connection pool. `admission-postgres-max-conns` limits it to `10` connections by default and must be at least `1`; it has no effect with SQLite. When all of them are in use, further work waits for a free connection. The limit covers admission only: the other stores share a separate pool, limited by [`postgres-max-conns`](#postgresql-connections).

Admission has two fixed time limits, with SQLite and PostgreSQL. Both include the wait for a connection. A Register gives up after 30 s and is answered with 5.03, so the device can retry. The time it waited for its turn before that (`max-concurrent-admissions`) does not count. Recording an uplink receipt gives up after 5 s; the server logs the failure, and a Send can then be answered with 5.03. Missing receipts are reported as [gaps](API.md#uplink-receipt-gaps).

When enabled, Register asks the policy service about each new authenticated identity and rejects it unless the service allows it. Admitted devices and authenticated registrations restored at startup are not asked again and are never disconnected by this setting. See [Appendix D of the API document](API.md#appendix-d-admission-hook).
