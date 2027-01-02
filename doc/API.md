# Northbound API v1

This document describes the HTTP API contract. Some parts are implemented and others remain open; see Appendix B for implementation status.

It replaces nothing: `leshanapi` stays, only so the Zephyr interop suite runs unchanged. It is not a product API and new features do not go there.

## 1. Principles

- **One API for everyone.** The open-source server and the hosted console use the same API. The console has no private back door.
- **Devices are durable, sessions are not.** A device exists before its first registration and after its last. Its registration is a sub-resource that comes and goes.
- **Every downlink is an operation.** Read, Write, Execute and the rest create an Operation resource that is queued, sent and completed. A caller can wait for the result or come back later. Sleeping and offline devices need no special handling by the caller.
- **No content formats on the API.** Callers send and receive typed JSON values. The server picks TLV, SenML, LwM2M CBOR and so on per device, and a caller can force one when testing a device.
- **Events are a durable log.** Registration, notification, Send and operation events get sequence IDs, can be replayed, and are delivered over SSE and webhooks.
- **Multi-tenant from day one.** A single-tenant install has one implicit tenant called `default`.

## 2. Conventions

Every `/v1` response includes `X-Request-Id`. A supplied ID is echoed if it contains 1–128 ASCII letters, digits, `.`, `_` or `-`; otherwise the server generates a random ID. Use it to correlate a response with its access log entry.

| Topic | Rule |
|---|---|
| Base URL | `https://<host>/v1`. Health and metrics live outside `/v1` (§18). |
| Encoding | JSON, UTF-8, `camelCase` field names. Unknown request fields are rejected (400), so typos fail. |
| Times | RFC 3339 strings in UTC with optional fraction, e.g. `2026-10-08T10:00:00.250Z`. |
| Durations | Integer seconds, with field names ending in `Seconds` (`ttlSeconds`, `lifetimeSeconds`). The LwM2M attribute names (`pmin`, `pmax`, ...) keep their spec names and are also seconds. |
| IDs | Server-generated IDs are prefixed ULIDs: `op_01J9...`, `obs_...`, `fw_...`, `job_...`, `evt_...`, `key_...`, `wh_...`. They sort by creation time. Job-dispatched operation IDs are deterministic ULIDs timestamped at job creation so retries are idempotent. |
| Devices | A device is addressed by its LwM2M endpoint name, percent-encoded in the path: `/v1/devices/urn:imei:350000000000001`. A `/` in an endpoint name is sent as `%2F`. |
| LwM2M paths | In request and response bodies, never in URLs: `"/3/0/1"`. A gateway end device is addressed with a separate `prefix` field (§14). |
| Pagination | `?limit=` (default 50, max 500) and `?cursor=`. Responses are `{"items": [...], "nextCursor": "..."}`; no `nextCursor` means the last page. |
| Filtering | `?selector=` uses label selectors: `env=prod,region in (eu,us),!beta`. List endpoints also take the specific filters listed with them. |
| Idempotency | Every `POST` accepts an `Idempotency-Key` header. A retry with the same key within 24 h returns the first response and creates nothing. A 5xx response is not kept: the retry runs again. The keys of operation creates are in memory: after a server restart a retry creates another operation. Device-create retries require `credentials:write` when the original or retry body supplies inline credentials; unclassifiable bodies and older replay records are treated as requiring that scope. |
| Concurrency | Mutable resources carry an `ETag`. `PUT`, `PATCH` and `DELETE` accept `If-Match`; a mismatch is 412. |
| Partial updates | `PATCH` uses JSON Merge Patch (RFC 7396), `Content-Type: application/merge-patch+json`. |
| Errors | `application/problem+json` (RFC 9457), see below. |
| Versioning | `/v1` only changes in backward-compatible ways: new fields, new endpoints, new enum values. Clients must ignore unknown fields and treat unknown enum values as "other". A breaking change is `/v2`. |
| Contract | The machine-readable form is OpenAPI 3.1 at `GET /v1/openapi.json`, generated from the implementation. This document is the design it must match. |

### Errors

```json
{
  "type": "about:blank",
  "title": "Not Found",
  "status": 404,
  "detail": "no device urn:imei:350000000000001 in tenant acme",
  "code": "device_not_found"
}
```

`type` is `about:blank` (RFC 9457): it describes the HTTP status without a deployment-specific domain or configuration. `title` is the standard HTTP status text, such as `Bad Request`, `Unauthorized`, `Forbidden` or `Not Found`; `status` matches the response's HTTP status. `detail` describes the specific failure without exposing credentials. `code` is the stable, machine-readable identifier for that failure. Clients must use `code` for programmatic error handling, not `type`, `title` or `detail`. The optional `errors` extension lists field-level validation failures when supplied; `WriteProblem` currently omits it.

A device answering a request with an error code is **not** an HTTP error. The operation completes with `status: "failed"` and the CoAP code (§6.4); the HTTP call that fetched it returns 200. HTTP errors are only about the API call itself.

| HTTP | When |
|---|---|
| 400 | Malformed request, unknown field, invalid LwM2M path, a value that does not match the object model, or an obviously weak PSK (BS-10) |
| 401 | Missing or invalid credentials |
| 403 | Authenticated, but the scope or role does not allow it |
| 404 | Unknown resource, or one that belongs to another tenant (never 403, so tenants cannot probe) |
| 409 | Conflicts with current state: a second firmware update on one device, deleting firmware that an update uses, or reusing a device create operation ID with a different request (`code: "operation-id-reused"`, §5.5) |
| 412 | `If-Match` mismatch |
| 422 | Valid JSON that the server refuses: invalid bootstrap config |
| 429 | Rate limited, with `Retry-After` |
| 501 | An unsupported feature, e.g. RPK credentials (`code: "rpk_unsupported"`) |

## 3. Authentication, authorisation and tenancy

Every `/v1` request carries `Authorization: Bearer <token>`. Two kinds of token are accepted:

- **API keys** for machines: opaque strings `lwm_<id>_<secret>`, created through §17.2. The server stores only a hash.
- **JWTs** for people, issued by an OIDC provider the deployment trusts. The server validates them against the issuer's JWKS. The issuer, audience and the claim names for tenant and roles are server configuration. The hosted console's identity provider is one such issuer.

The tenant is part of the credential, never of the URL. An API key belongs to one tenant; a JWT names its tenant in a claim. Every resource belongs to exactly one tenant, and nothing crosses tenants.

**Scopes.** API keys carry scopes; JWT roles map to the same scopes.

| Scope | Allows |
|---|---|
| `devices:read` | Devices, registrations, state, time series, models, observations, operations, events |
| `devices:write` | Create, change and delete devices; profiles |
| `operations:write` | Create and cancel operations and observations |
| `operations:raw` | The `raw` operation type (§6.3), separate because it bypasses all validation |
| `credentials:write` | Device credentials, trust anchors, EST settings. Secrets are write-only for everyone. |
| `bootstrap:write` | Bootstrap configs |
| `firmware:write` | Firmware artifacts and updates |
| `jobs:write` | Fleet jobs |
| `admin` | API keys, webhooks, settings, audit log; implies all of the above |
| `platform` | Tenant management (§17.1). Only for the operator of a multi-tenant deployment. |

| Role | Scopes |
|---|---|
| `viewer` | `devices:read` |
| `operator` | `viewer` plus `operations:write`, `firmware:write`, `jobs:write` |
| `admin` | `admin` |

**How a device reaches its tenant.** A device on the wire carries no tenant, so the server resolves it from the credential: a PSK identity or OSCORE context leads to a provisioned device and so to its tenant. An X.509 certificate leads to the tenant whose trust anchor (§9.3) issued it. Endpoint names are unique per deployment, because they are the registration key on the CoAP side. An unknown endpoint over NoSec has no tenant; it is accepted only when the deployment allows auto-provisioning into one tenant (§17.3).

## 4. Resources at a glance

| Resource | Path |
|---|---|
| Devices | `/v1/devices`, `/v1/devices/{ep}` |
| Device create outcomes | `/v1/device-creates/{operationId}` |
| Registration | `/v1/devices/{ep}/registration` |
| Device model | `/v1/devices/{ep}/model` |
| Operations | `/v1/devices/{ep}/operations`, `/v1/operations/{id}` |
| Observations | `/v1/devices/{ep}/observations`, `/v1/observations/{id}` |
| State and time series | `/v1/devices/{ep}/state`, `/v1/devices/{ep}/timeseries` |
| Credentials | `/v1/devices/{ep}/credentials`, `/v1/trust-anchors`, `/v1/est` |
| Bootstrap | `/v1/devices/{ep}/bootstrap`, `/v1/devices/{ep}/bootstrap/credentials`, `/v1/devices/{ep}/bootstrap/sessions` |
| Firmware | `/v1/firmware`, `/v1/devices/{ep}/firmware-updates` |
| Fleet jobs | `/v1/jobs` |
| Device profiles | `/v1/device-profiles` |
| Gateway end devices | `/v1/devices/{ep}/end-devices` |
| Object models | `/v1/models` |
| Events | `/v1/events`, `/v1/devices/{ep}/events`, `/v1/webhooks` |
| Tenancy and access | `/v1/tenants`, `/v1/api-keys`, `/v1/settings`, `/v1/audit-log` |
| Server | `/v1/info`, `/v1/openapi.json`, `/healthz`, `/readyz`, `/metrics` |

## 5. Devices and registrations

### 5.1 Device

```json
{
  "endpoint": "urn:imei:350000000000001",
  "name": "Pump 7, hall B",
  "labels": {"env": "prod", "site": "rotterdam"},
  "profile": "dp_01J9...",
  "status": "registered",
  "lastSeenAt": "2026-10-08T09:58:12Z",
  "createdAt": "2026-09-01T12:00:00Z",
  "updatedAt": "2026-10-01T08:00:00Z",
  "registration": { "...": "the current registration, §5.3, or null" }
}
```

`status` is computed, never written:

| Status | Meaning |
|---|---|
| `never-seen` | Provisioned, never registered |
| `registered` | Registered and reachable |
| `sleeping` | Registered in queue mode and not reachable right now (QM-02); operations queue until it wakes |
| `offline` | Was registered; the registration ended (de-registered, expired or removed) |

| Method | Path | Description |
|---|---|---|
| `GET` | `/v1/devices` | List. Filters: `selector`, `status`, `profile`, `lwm2mVersion`, `binding`, `object` (has object ID, e.g. `object=5`), `q` (substring of endpoint or name). Sort: `sort=endpoint\|-lastSeenAt\|createdAt`. |
| `POST` | `/v1/devices` | Create (pre-provision). Body: `endpoint` (required), `name`, `labels`, `profile`, and optionally `credentials` (§9.1) and `bootstrap` (§10) to provision everything in one call. |
| `GET` | `/v1/devices/{ep}` | Get, with the current registration embedded |
| `PATCH` | `/v1/devices/{ep}` | Change `name`, `labels`, `profile` |
| `DELETE` | `/v1/devices/{ep}` | Delete the device, its credentials, bootstrap config, observations, queued operations and state. An active registration is removed first (reason `removed`). Time series and events are kept until their retention ends. |

### 5.2 Auto-created devices

A registration from an endpoint that has no device record creates one when §17.3 allows it. The device gets the tenant's default profile and the label `provisioning=auto`.

### 5.3 Registration

The current session of a device: what it sent in its last Register and Update (C §6.2).

```json
{
  "id": "rd_7f3a",
  "lwm2mVersion": "1.2",
  "lifetimeSeconds": 86400,
  "binding": "UQ",
  "queueMode": true,
  "sms": "+31600000000",
  "profileIds": ["oma:1"],
  "rootPath": "",
  "objects": [
    {"id": 3, "version": "1.2", "instances": [0]},
    {"id": 3303, "version": "1.1", "instances": [0, 1]}
  ],
  "contentFormats": ["senml-cbor", "lwm2m-cbor", "tlv"],
  "identity": {"mode": "psk", "pskIdentity": "pump-7"},
  "transport": "U",
  "address": "203.0.113.7:52114",
  "awake": false,
  "registeredAt": "2026-10-08T06:00:00Z",
  "lastUpdateAt": "2026-10-08T09:58:12Z",
  "expiresAt": "2026-10-09T09:58:12Z"
}
```

- `identity.mode` is one of `none`, `psk`, `rpk`, `x509`, `oscore`, `broker`; the fields that apply to the mode are set (`pskIdentity`, `certificateSubject`, `publicKey`, `oscoreSenderId`).

`broker` means the operator enabled the trusted MQTT broker ACL contract described in `doc/config.md`; the endpoint is inferred from the topic, not supplied as a verified publisher credential. No password is exposed.
- `contentFormats` use the names in §7.3.

| Method | Path | Description |
|---|---|---|
| `GET` | `/v1/devices/{ep}/registration` | The current registration; 404 `not_registered` if none |
| `DELETE` | `/v1/devices/{ep}/registration` | Remove it as an operator action: observations end, queued operations for this session are dropped, the transport session is closed where the binding allows it. Event `registration.deleted` with reason `removed`. The device can register again. |
| `GET` | `/v1/devices/{ep}/registrations` | Past registrations (newest first), kept as long as the event retention |

### 5.4 Device model

`GET /v1/devices/{ep}/model` returns the object definitions at the versions this device registered, resolved against the model registry (§15), so a UI can draw the object tree with names, units, types and allowed operations without a second lookup:

```json
{"objects": [{"id": 3, "version": "1.2", "instances": [0], "definition": { "...": "§15 object" }}]}
```

Objects with no known definition have `"definition": null`.

### 5.5 Device create outcomes

Device create outcomes let a client resolve an uncertain create and retry without creating a second device. The client generates `operationId`, an opaque string of 1–128 characters from `[A-Za-z0-9._~-]`; an invalid ID returns 400 `invalid-argument`. Records are keyed by `(tenant, operationId)`, with the tenant taken only from the authenticated key. Different tenants can use the same ID independently.

`PUT /v1/device-creates/{operationId}` accepts inline PSK credentials with `credentials:write` scope and inline `bootstrap` with `bootstrap:write` scope. For a `server: "self"` bootstrap entry, `security.psk.generate: true` generates a PSK and also requires `credentials:write`. Generated external-server credentials and combining generated self credentials with inline `credentials` are not supported. Atomic provisioning requires compatible stores, as for `POST /v1/devices`.

For a successful generated PSK, the first 201 response alone includes `generatedCredentials`, an array containing `serverIndex` (the zero-based index in `bootstrap.servers`), `identity`, and `key` (a `base64:`-prefixed key). Save the key securely when receiving this response. The stored outcome and audit log contain no generated key, so a GET or replay returns the outcome without `generatedCredentials`; a lost first response cannot be recovered by retrying.

The fingerprint covers the canonical JSON body. Requests without credentials or bootstrap use `sha256:<digest>`. Requests containing credentials or bootstrap use a random per-operation salt and SHA-256 over the salt and canonical body. Their prefixes are `salted-sha256`, `salted-bootstrap`, or `salted-both`, followed by the hex salt and digest separated by colons. Outcome records never store plaintext request bodies or bootstrap secrets. Retrying requires the identical body and the scopes required by the original request.

| Case | Response |
|---|---|
| Unknown ID, valid body and available endpoint | Atomically create the device and outcome in one transaction; return 201 with `status: "committed"`. |
| Unknown ID, validation failure | Record `status: "not-created"`, `reason: "invalid"`; return 200 with the outcome. |
| Unknown ID, endpoint already exists in any tenant | Record `status: "not-created"`, `reason: "endpoint-conflict"`; return 200 with the outcome. Do not reveal whether another tenant owns the endpoint or attribute a pre-existing device to this operation. |
| Known ID, same fingerprint | Return the stored outcome unchanged with 200. Create nothing and emit no second `device.created` event or audit entry. |
| Known ID, different fingerprint | Return 409 problem `operation-id-reused`; create nothing. |
| Known ID, `reason: "fenced"` | Return the stored `not-created` outcome with 200 regardless of body. |

`GET /v1/device-creates/{operationId}` returns the outcome. If no record exists for the caller's tenant and ID, it atomically inserts and returns `status: "not-created"`, `reason: "fenced"`, so a later create with that ID cannot commit while the fence remains. A lookup of an ID used by another tenant only fences the caller's own namespace and reveals nothing about the other tenant.

`DELETE /v1/device-creates/{operationId}` acknowledges a terminal outcome and removes the record: 204 on success; 404 if no outcome exists. A pending outcome cannot be acknowledged; DELETE returns 409 problem `operation-pending`. After DELETE the ID is unknown again: GET inserts a new fence, and PUT follows the unknown-ID rules above. There is no automatic expiry in v1.

GET's lookup-or-fence and PUT's create-or-return-outcome are ordered atomically: if GET fences first, PUT cannot create while the fence remains; if PUT commits first, GET returns the committed outcome. DELETE is cleanup, not a fence. To avoid a delayed PUT creating a device after cleanup, the client must DELETE only after obtaining a terminal outcome and ensuring no PUT for that ID remains in flight and it will never retry that operation ID. Use a fresh ID, for example a UUIDv4, for each logical create.

An outcome has the following JSON shape:

```json
{
  "operationId": "create-pump-7",
  "status": "committed",
  "endpoint": "pump-7",
  "fingerprint": "sha256:<hex>",
  "createdAt": "2026-10-08T09:58:12Z",
  "completedAt": "2026-10-08T09:58:12Z"
}
```

`reason` and `endpoint` are optional; `operationId`, `status`, `fingerprint`, `createdAt` and `completedAt` are present. `fingerprint` is JSON `null` for a bodyless fence, not the hash of an empty body. For `pending`, `fingerprint` is the request fingerprint if known, otherwise JSON `null`; `completedAt` is JSON `null` for `pending`. For terminal outcomes `completedAt` is a timestamp, and `fingerprint` is the request fingerprint except for a bodyless fence.

| Status | Meaning |
|---|---|
| `pending` | Not yet terminal. This implementation is atomic and never persists it, but clients must accept it. |
| `committed` | The device and outcome were created atomically. |
| `not-created` | No device was created by this operation; `reason` explains why. |

| Reason | Meaning |
|---|---|
| `invalid` | The request failed validation. |
| `endpoint-conflict` | The endpoint already exists. |
| `fenced` | A GET found no outcome and fenced the ID. |

Mutations are audited like `POST /v1/devices`; the scope is the same as device create.

## 6. Operations

### 6.1 Lifecycle

`POST /v1/devices/{ep}/operations` creates an operation. The body is one of the types in §6.3, with these common fields:

| Field | Default | Meaning |
|---|---|---|
| `type` | required | §6.3 |
| `ttlSeconds` | 86400 (tenant setting) | How long the operation may wait before delivery. Past it, it ends as `expired`. 0 means "now or never": an operation that cannot be sent at once ends as `expired` right away. |
| `whenOffline` | `queue` | For a device with no registration: `queue` keeps the operation until the device registers again (within `ttlSeconds`); `reject` fails the call with 409 `not_registered`. |
| `prefix` | none | Gateway end device (§14) |
| `format` | none | Forces the request Content-Format (§7.3). For testing devices; normally omitted. A forced write or create format that requires a particular LwM2M version is rejected with 400 when no current registration establishes that version. Formats are checked again against the registration used for delivery. |
| `accept` | none | Forces the response Content-Format |

```
POST /v1/devices/urn:imei:350000000000001/operations?wait=30
{"type": "read", "paths": ["/3/0"]}
```

`?wait=N` (0 to 60 seconds) holds the response until the operation ends or N seconds pass. If it ends in time the reply is **200** with the finished operation; otherwise **202** with its current state and a `Location` header. Without `wait`, the reply is always 202. If the store fails during the wait, the reply has the operation's last known state; `GET` the operation again to follow it.

`requestId`, when present, is the creating `/v1` request's `X-Request-Id`; older or non-HTTP operations may omit it.

```json
{
  "id": "op_01J9Z0...",
  "requestId": "abc-123",
  "device": "urn:imei:350000000000001",
  "type": "read",
  "request": {"paths": ["/3/0"]},
  "status": "succeeded",
  "createdAt": "2026-10-08T10:00:00Z",
  "sentAt": "2026-10-08T10:00:00.020Z",
  "completedAt": "2026-10-08T10:00:00.410Z",
  "expiresAt": "2026-10-09T10:00:00Z",
  "createdBy": {"kind": "apiKey", "id": "key_01J..."},
  "job": null,
  "result": {
    "code": "2.05",
    "format": "senml-cbor",
    "values": [
      {"path": "/3/0/0", "type": "string", "value": "Acme"},
      {"path": "/3/0/9", "type": "integer", "value": 87}
    ]
  }
}
```

| Status | Terminal | Meaning |
|---|---|---|
| `queued` | no | Waiting: the device is sleeping or offline, or an earlier operation for it is in flight |
| `sent` | no | On the wire, awaiting the response |
| `succeeded` | yes | The device answered 2.xx |
| `failed` | yes | The device answered 4.xx or 5.xx (`result.code`), or the request could not be encoded (`error.code: "encode"`) |
| `timeout` | yes | No answer within the exchange lifetime, retransmissions included. Also when the server restarted before the result was stored, or the store did not confirm in time that the operation was about to be sent. After a restart the device may have executed the operation, so repeating an Execute or Create is not safe: check the device first |
| `expired` | yes | `ttlSeconds` ran out before delivery |
| `dropped` | yes | The registration it was queued for ended and `whenOffline` is `reject` (ErrQueueDropped) |
| `cancelled` | yes | Cancelled through the API before it was sent |

Failed and timed-out operations carry `error`:

```json
{"status": "failed", "result": {"code": "4.04"}, "error": {"code": "not_found", "message": "Not Found"}}
```

The `error.code` values for device answers: `bad_request` (4.00), `unauthorized` (4.01), `bad_option` (4.02), `forbidden` (4.03), `not_found` (4.04), `method_not_allowed` (4.05), `not_acceptable` (4.06), `request_entity_incomplete` (4.08), `precondition_failed` (4.12), `request_entity_too_large` (4.13), `unsupported_content_format` (4.15), `internal_server_error` (5.00), `not_implemented` (5.01), `service_unavailable` (5.03). Others: `timeout`, `encode`, `decode` (the answer could not be decoded; `result.payload` carries it base64), `transport`.

### 6.2 Delivery

- **Per-device order.** Operations for one device are sent in creation order, one at a time (CoAP NSTART=1). An operation is `queued` behind the one in flight.
- **Queue mode.** For a sleeping device, operations wait until it wakes (QM-02). If the device has an SMS number and the tenant enables it (§17.3), the server sends a Registration Update Trigger by SMS to wake it (T §6.6).
- **Across registrations.** A queued operation survives a re-registration and is sent in the new session, unless `whenOffline` is `reject`.
- **Cancellation.** `DELETE /v1/operations/{id}` cancels a `queued` operation (204). A `sent` one cannot be recalled: 409 `already_sent`.

| Method | Path | Description |
|---|---|---|
| `POST` | `/v1/devices/{ep}/operations` | Create |
| `GET` | `/v1/devices/{ep}/operations` | List for a device. Filters: `status`, `type`, `job`, `requestId` (exact match, 1–128 characters from `[A-Za-z0-9._-]`). Newest first. |
| `GET` | `/v1/operations` | List across devices, same filters plus `device`, `selector` |
| `GET` | `/v1/operations/{id}` | Get. Also takes `?wait=N`, to long-poll for the end. |
| `DELETE` | `/v1/operations/{id}` | Cancel a queued operation |

Finished operations are kept for the event retention (§17.3), then deleted.

### 6.3 Operation types

**Device management** (C §6.3)

| `type` | Body | LwM2M |
|---|---|---|
| `read` | `paths` (1 or more) | One path: Read (DM-01). More: Read-Composite (DM-12). |
| `write` | `values`, `mode` (`replace` or `partial`, default `partial`), `path` (optional) | With `path`: Write on that object, instance or resource; `replace` is PUT, `partial` is POST (DM-05). Without `path`: Write-Composite of `values` (DM-13). |
| `execute` | `path`, `arguments` (optional string, e.g. `"0='a',1"`) | Execute (DM-08) |
| `create` | `path` (`/o`), `values`. Instance ID taken from the values' paths, or assigned by the device when absent (DM-09). | Create |
| `delete` | `path` (`/o/i`) | Delete (DM-10) |
| `discover` | `path`, `depth` (optional, 1.2) | Discover (DM-04). The result has `links` (§7.4), no `values`. |
| `write-attributes` | `path`, `attributes` (§8.2). A `null` attribute removes it. | Write-Attributes (ATT-01) |

For a device-assigned instance, give resource values as `/o/r`, for example
`{"type":"create","path":"/3303","values":[{"path":"/3303/5700","type":"float","value":23}]}`.
The request uses TLV without an Object Instance wrapper. The returned
`result.location`, when supplied by the device, identifies the new instance
(for example `/3303/7`). At least one `/o/r` resource is required to select
this form. Do not mix these paths with explicit-instance paths. Resource
instance values are not supported in this form. Explicit instance creation
continues to use `/o/i/r` paths.

**Server account and access control** (C §6.2, C §8)

| `type` | Body | LwM2M |
|---|---|---|
| `read-acl` | none | Read /2; the result has `acl` (below) |
| `set-rights` | `aclInstance`, `shortServerId`, `rights` (subset of `read`, `write`, `execute`, `delete`, `create`) | Partial update of /2/x/2 (DM-14) |
| `set-lifetime` | `lifetimeSeconds` | Write /1/x/1 or /{prefix}/1/x/1 |
| `set-binding` | `binding` | Write /1/x/7 or /{prefix}/1/x/7 (REG-25) |
| `set-preferred-transport` | `binding` (one letter) | Write /1/x/22 or /{prefix}/1/x/22 (GEN-14) |
| `set-profile-hash-algorithm` | `suite` | Write /1/x/27 or /{prefix}/1/x/27 (PROF-10) |
| `advertise-versions` | none | Write the supported LwM2M versions to /1/x/25 (REG-26) |
| `trigger-update` | `binding` (optional) | Execute /1/x/8 (REG-19, GEN-15) |
| `trigger-bootstrap` | none | Execute /1/x/9 (BS-11) |
| `disable` | none | Execute /1/x/4 (REG-24) |
| `sync-clock` | none | Write the server time to /3/0/13, or /{prefix}/3/0/13 for a gateway end device |

**Firmware** (§11 runs whole updates; these are the single steps)

| `type` | Body | LwM2M |
|---|---|---|
| `firmware-reset` | `viaPackage` (bool) | Reset /5 by writing an empty Package URI, or an empty Package with `viaPackage` |

**Escape hatch** (scope `operations:raw`)

| `type` | Body | LwM2M |
|---|---|---|
| `raw` | `method` (`GET`, `PUT`, `POST`, `DELETE`, `FETCH`, `iPATCH`), `path`, `query` (list), `format`, `accept`, `payload` (base64) | One CoAP request on the normal path: queue mode and timeouts apply. The result has `code`, `format` and `payload` (base64). |

`read-acl` result:

```json
{"acl": [{"instance": 0, "object": 3, "objectInstance": 0, "owner": 1,
          "rights": {"1": ["read", "write", "execute"], "0": ["read"]}}]}
```

Reboot and factory reset are `execute` on `/3/0/4` and `/3/0/5`; they get no type of their own.

### 6.4 Results

| Field | Present for |
|---|---|
| `code` | Every answered operation: the CoAP response code as `"2.05"` |
| `format` | Answers with a payload: the Content-Format name (§7.3) |
| `values` | Read and the reads of composite operations (§7) |
| `links` | Discover (§7.4) |
| `location` | Create: the created instance, `"/3303/2"` |
| `acl` | `read-acl` |
| `payload` | `raw`, and any answer the server could not decode (base64) |

A successful `read` or `write` also updates the device state (§8.3).

## 7. Values

### 7.1 Value

A payload is a flat list of values, one per resource or resource instance, the way SenML and the server core represent it:

```json
[
  {"path": "/3/0/0", "type": "string", "value": "Acme"},
  {"path": "/3/0/7/0", "type": "integer", "value": 3800},
  {"path": "/3/0/13", "type": "time", "value": "2026-10-08T10:00:00Z"},
  {"path": "/3303/0/5700", "type": "float", "value": 21.5, "timestamp": "2026-10-08T09:59:00Z"},
  {"path": "/5/0/0", "type": "opaque", "value": "AAECAw=="},
  {"path": "/10/0/1", "type": "objlnk", "value": "3:0"},
  {"path": "/3303/1"}
]
```

| Field | Meaning |
|---|---|
| `path` | `/o/i/r` or `/o/i/r/ri` |
| `type` | §7.2. In requests, optional when the object model knows the resource; required for unknown objects. |
| `value` | JSON form per type |
| `timestamp` | Time of a measurement, when the device sent one (SenML `t`) |
| `prefix` | Gateway end device (§14), when the payload mixes devices |

An entry with a path and no `type` or `value` is an empty object instance (`/o/i`) or an empty multi-instance resource (`/o/i/r`).

### 7.2 Types

| `type` | JSON value | Notes |
|---|---|---|
| `string` | string | |
| `integer` | number, or a decimal string outside ±(2^53−1) | Signed 64-bit. The string form keeps JavaScript clients exact. |
| `unsigned` | number, or a decimal string above 2^53−1 | LwM2M 1.1+ |
| `float` | number | `"NaN"`, `"Infinity"` and `"-Infinity"` as strings |
| `boolean` | boolean | |
| `opaque` | base64 string (RFC 4648 §4, padded) | |
| `time` | RFC 3339 string | Whole seconds on the wire |
| `objlnk` | `"oid:iid"` | `"65535:65535"` is the null link |
| `corelnk` | string, CoRE link-format | LwM2M 1.1+ |

Writes are checked against the device's object model before they are sent (DM-06): an unknown resource, a read-only resource, a wrong type or a value outside the defined range is a 400 on the API call, and nothing goes to the device.

### 7.3 Content-Format names

| Name | Content-Format |
|---|---|
| `text` | 0 |
| `link-format` | 40 |
| `opaque` | 42 |
| `cbor` | 60 |
| `senml-json` | 110 |
| `senml-cbor` | 112 |
| `senml-etch-json` | 320 |
| `senml-etch-cbor` | 322 |
| `tlv` | 11542 |
| `oma-json` | 11543 |
| `lwm2m-cbor` | 11544 |

### 7.4 Links

Discover results and registration object lists as JSON instead of link-format:

```json
[
  {"path": "/3", "attributes": {"ver": "1.2"}},
  {"path": "/3/0", "attributes": {"pmax": 60}},
  {"path": "/3/0/7", "dim": 2}
]
```

## 8. Observations, attributes and state

### 8.1 Observations

An observation is a standing request for notifications (C §6.4).

```
POST /v1/devices/{ep}/observations
{"paths": ["/3303/0/5700"], "attributes": {"pmin": 10, "pmax": 300, "st": 0.5}, "persistent": true}
```

| Field | Default | Meaning |
|---|---|---|
| `paths` | required | One path: Observe. More: Observe-Composite (OBS-05). |
| `attributes` | none | §8.2. For LwM2M 1.2 devices they go in the Observe request (OBS-06); for 1.0 and 1.1 a Write-Attributes on the path comes first. |
| `persistent` | `true` | Re-establish after every new registration and after a server restart. `false` ends the observation with the registration (OBS-03). |
| `prefix`, `format`, `accept` | none | As for operations |

```json
{
  "id": "obs_01J9...",
  "device": "urn:imei:350000000000001",
  "paths": ["/3303/0/5700"],
  "attributes": {"pmin": 10, "pmax": 300, "st": 0.5},
  "persistent": true,
  "status": "active",
  "source": "api",
  "establishedAt": "2026-10-08T10:00:01Z",
  "lastNotificationAt": "2026-10-08T10:05:01Z",
  "notificationCount": 31,
  "error": null
}
```

`status` is `pending` (waiting for the device, as a queued operation would), `active`, `failed` (the device refused; `error` says why; a persistent observation retries at the next registration) or `ended`. `source` is `api` or `profile` (§12); profile observations cannot be deleted one by one.

| Method | Path | Description |
|---|---|---|
| `POST` | `/v1/devices/{ep}/observations` | Create. Also takes `?wait=N`. |
| `GET` | `/v1/devices/{ep}/observations` | List for a device |
| `GET` | `/v1/observations/{id}` | Get |
| `PATCH` | `/v1/observations/{id}` | Change `attributes`. The server writes them and re-creates the observation (ATT-12); the ID stays. |
| `DELETE` | `/v1/observations/{id}` | End it. `?mode=active` (default) sends a cancel to the device (OBS-02); `mode=passive` forgets it and resets the next notification. |

Notifications arrive as `notification` events (§16) and update the device state.

### 8.2 Notification attributes

`pmin`, `pmax`, `epmin`, `epmax` (seconds), `gt`, `lt`, `st` (numbers), `edge` (0 or 1), `con` (0 or 1), `hqmax` (integer), with the meaning and validity rules of C §5.1 (ATT-02 to ATT-10). An invalid combination, e.g. `lt` above `gt` with no `st`, is a 400.

### 8.3 Device state

The last known value of every resource the server has seen, from reads, writes, notifications and Sends. A UI shows a device without waking it.

`GET /v1/devices/{ep}/state?paths=/3/0,/3303&prefix=`

```json
{"values": [
  {"path": "/3/0/9", "type": "integer", "value": 87,
   "receivedAt": "2026-10-08T09:58:12Z", "source": "notification"}
]}
```

`source` is `read`, `write`, `notification` or `send`; `timestamp` is set when the device sent one. A successful `delete` drops the instance from the state.

### 8.4 Time series

The history of numeric and boolean resources, from notifications and Sends (and reads, if the profile says so).

`GET /v1/devices/{ep}/timeseries?path=/3303/0/5700&from=...&to=...&interval=300&aggregate=avg`

| Parameter | Meaning |
|---|---|
| `path` | One resource; repeat the parameter for more |
| `from`, `to` | RFC 3339; default the last 24 h |
| `interval`, `aggregate` | Bucket seconds and `avg`, `min`, `max`, `sum`, `count`, `first` or `last`. Without them, raw points, paged. |

```json
{"series": [{"path": "/3303/0/5700", "points": [{"t": "2026-10-08T09:00:00Z", "v": 21.4}]}]}
```

Points use the device timestamp when there is one, else the receive time. Retention is per profile (§12). Time series are an optional capability (`GET /v1/info`); a deployment without a time-series store answers 501 `timeseries_disabled`.

## 9. Credentials and trust

### 9.1 Device credentials

The credential the device uses towards this LwM2M Server (T §5.2).

```
PUT /v1/devices/{ep}/credentials
{"psk": {"identity": "pump-7", "key": "hex:a5e112b03c7789d42e50c981a693ff06"}}
```

Exactly one of:

| Field | Body | Notes |
|---|---|---|
| `psk` | `identity`, `key`; or `{"generate": true}` | Keys are `hex:` or `base64:` prefixed, at least 16 bytes, and must not be obvious low-entropy patterns (BS-10). Generate keys using a cryptographic random generator; passing these checks does not prove entropy. `generate` creates a random identity and 32-byte key and returns them **once** in the response. |
| `x509` | `{}` | The device's certificate must chain to one of the tenant's trust anchors (§9.3) and carry the endpoint name as CN |
| `rpk` | `publicKey` (base64 SubjectPublicKeyInfo) | 501 `rpk_unsupported`: RPK is not supported, because pion/dtls has no RFC 7250 |

And optionally `oscore`: `masterSecret`, `senderId`, `recipientId`, `masterSalt`, `idContext`, `aeadAlgorithm`, `hmacAlgorithm` (Core E.9), for OSCORE alone or on top of (D)TLS. Mixed PSK+OSCORE writes are supported atomically when the device, security and OSCORE credentials use the same memory or SQLite store. By default, standalone OSCORE credentials with the memory device store are lost on restart; with the SQLite device store they return 501. Go API users can explicitly opt into persistent SQLite credentials by setting `apiv1.Options.OSCORECredentials` to `sqlite.OSCORECredentials(devices)` for their SQLite device store. This does not wire credentials into transport authentication or provide durable sender sequences; a successful PUT alone does not establish functioning OSCORE device authentication. Sender and recipient IDs must differ, and sender key tuples must be unique across the deployment.

| Method | Path | Description |
|---|---|---|
| `PUT` | `/v1/devices/{ep}/credentials` | Set or replace. Either ends the registration, also one made without security before the first credential: the device must register again with the new credential. Replacing closes sessions that used the old credential, except for the OSCORE limitation below. |
| `GET` | `/v1/devices/{ep}/credentials` | The credential without secrets: `{"psk": {"identity": "pump-7"}, "oscore": {"senderId": "...", "recipientId": "..."}, "updatedAt": "..."}` |
| `DELETE` | `/v1/devices/{ep}/credentials` | Revoke: the credential, registration and session go together, except for the OSCORE limitation below. Event `credentials.revoked`. |

**OSCORE limitation:** Credential replacement or deletion removes cached contexts for new exchanges. Responses from old contexts are rejected if revocation completes before the transport accepts them; a response accepted earlier may still reach its caller afterward. Active observation notifications are not revoked. The daemon currently supports store-backed OSCORE lookup only with SQLite. Full revocation and memory-store coverage are tracked in [#496](https://github.com/fiumaralabs/lwm2m/issues/496).

A PSK identity is unique within the deployment: a duplicate is 409 `duplicate_psk_identity`.

### 9.2 Server identity

`GET /v1/info` returns the server's certificate chain (PEM), which a bootstrap config or factory provisioning puts into /0/x/4 for X.509 devices.

### 9.3 Trust anchors

CA certificates whose device certificates the tenant accepts.

| Method | Path | Description |
|---|---|---|
| `POST` | `/v1/trust-anchors` | `{"name": "factory CA 2026", "certificates": "-----BEGIN CERTIFICATE-----..."}` |
| `GET` | `/v1/trust-anchors`, `/v1/trust-anchors/{id}` | List, get (subject, issuer, validity, fingerprint) |
| `DELETE` | `/v1/trust-anchors/{id}` | Remove. Existing sessions stay until they end. |

### 9.4 EST

EST over CoAPs (RFC 9148): devices enrol for certificates issued by a tenant CA.

`PUT /v1/est`: `{"enabled": true, "issuer": {"certificate": "PEM", "privateKey": "PEM"}, "validityDays": 365, "selector": "env=prod"}`. Only devices matching `selector` may enrol. `GET` returns it without the key. The issuer becomes a trust anchor of the tenant automatically.

## 10. Bootstrap

### 10.1 Bootstrap config

What the Bootstrap-Server writes on a device (C §6.1). The API pairs each Security instance (/0) with its Server instance (/1) by short server ID, so callers never match instance IDs by hand.

```
PUT /v1/devices/{ep}/bootstrap
{
  "servers": [
    {
      "server": "self",
      "shortServerId": 1,
      "security": {"psk": {"generate": true}},
      "lifetimeSeconds": 86400,
      "binding": "UQ",
      "defaultMinPeriod": 10,
      "defaultMaxPeriod": 3600,
      "disableTimeoutSeconds": 86400,
      "notifyWhenDisabled": false,
      "bootstrapOnRegistrationFailure": true
    },
    {
      "uri": "coaps://other.example.com:5684",
      "shortServerId": 2,
      "security": {"x509": {"certificate": "PEM", "privateKey": "PEM", "serverCertificate": "PEM"}, "sni": "other.example.com"}
    }
  ],
  "bootstrapServer": {"accountTimeoutSeconds": 0, "clientHoldOffSeconds": 0},
  "acls": [{"object": 3, "instance": 0, "owner": 1, "rights": {"1": ["read", "write", "execute"]}}],
  "delete": ["/0", "/1"],
  "writes": [{"path": "/23/0", "values": [{"path": "/23/0/0", "type": "string", "value": "..."}]}],
  "options": {"format": "senml-cbor", "renumberSecurityInstances": true, "discover": false, "read": ["/1"], "refusePack": false}
}
```

| Field | Meaning |
|---|---|
| `servers[].server` | `"self"`: this deployment's LwM2M Server. The server fills in its own URI for the transport in `security`, and with `generate` it also sets the device credentials of §9.1, so one call provisions both sides. |
| `servers[].uri` | Any other LwM2M Server |
| `servers[].security` | `psk`, `x509` (with `certificate`, `privateKey`, `serverCertificate`), `rpk` (501, not supported), `none`, and optionally `oscore` (§9.1). Writes /0/x/2 to /0/x/5 and /21. |
| `servers[].securityInstance`, `serverInstance` | Optional fixed instance IDs; assigned otherwise |
| `bootstrapServer` | Changes to the device's own Bootstrap-Server account: /0/x/11 and /0/x/12 (BS-19) |
| `acls` | /2 instances. `instance: 65535` grants Create rights on the object (BS-25). |
| `delete` | Paths deleted before the writes. Default `["/0", "/1"]` (the BS account is kept, BS-04). |
| `writes` | Raw writes after the typed ones, for objects without typed fields (/23, /24, vendor objects; BS-22) |
| `options.format` | Forces the Bootstrap-Write format; otherwise the device's preferred format, else TLV (BS-02) |
| `options.renumberSecurityInstances` | Bootstrap-Discover first and renumber /0 instances around the BS account |
| `options.discover`, `options.read` | Bootstrap-Discover / and Bootstrap-Read of /1, /1/i, /2, /2/i after the writes (BS-05, BS-06) |
| `options.refusePack` | Answer Bootstrap-Pack-Request with 4.05 so the device falls back to Bootstrap-Request (BS-12) |

The config is validated on `PUT` (422 with field errors): short server IDs and instance IDs are unique, Create-rights ACL entries include the Create bit (BS-25), and keys are long enough (BS-10). Obvious low-entropy PSK patterns return 400 (BS-10); passing this heuristic does not prove entropy. When the config provisions at least one server account, ACL owners other than 65535 and non-default ACL server IDs must refer to an account provisioned in the same config (BS-26). With no server accounts in the config, references may point to accounts already on the device and are not checked.

| Method | Path | Description |
|---|---|---|
| `PUT` | `/v1/devices/{ep}/bootstrap` | Set or replace |
| `GET` | `/v1/devices/{ep}/bootstrap` | Get, without secrets |
| `DELETE` | `/v1/devices/{ep}/bootstrap` | Remove; the device's next Bootstrap-Request gets 4.03 unless its profile has a template (§12) |

### 10.2 Bootstrap credentials

`PUT/GET/DELETE /v1/devices/{ep}/bootstrap/credentials`, same body as §9.1: the credential the device uses towards the Bootstrap-Server. This is usually the factory credential. In `lwm2md` these credentials are stored, but the Bootstrap-Server does not use them yet: set its PSKs through the bootstrap REST API (`:8081`), again after each restart.

### 10.3 Bootstrap sessions

`GET /v1/devices/{ep}/bootstrap/sessions` lists what each bootstrap did, newest first:

```json
{
  "id": "bs_01J9...",
  "startedAt": "2026-10-08T06:00:00Z",
  "endedAt": "2026-10-08T06:00:03Z",
  "kind": "request",
  "identity": {"mode": "psk", "pskIdentity": "factory-7"},
  "format": "senml-cbor",
  "steps": [
    {"method": "DELETE", "path": "/0", "code": "2.02"},
    {"method": "PUT", "path": "/0/1", "format": "senml-cbor", "code": "2.04"},
    {"method": "POST", "path": "/bs", "code": "2.04"}
  ],
  "discover": [{"path": "/0/0", "attributes": {"ssid": 0}}],
  "reads": {"/1": [ "...values" ]},
  "status": "succeeded",
  "error": null
}
```

`kind` is `request` (Bootstrap-Request) or `pack` (Bootstrap-Pack-Request). `status` is `succeeded` or `failed`, with `error` (e.g. `finish_rejected` with the 4.06 the device sent). The `acl_unknown_server` error code indicates that a typed ACL owner or ACL entry references an unknown discovered server account (BS-26). Server-initiated bootstrap is the `trigger-bootstrap` operation (§6.3).

An optional `warnings` array contains machine-readable warning codes. `acl_validation_skipped` means Bootstrap-Discover returned 4.04 or 4.05, so discovered ACL server references were not validated and bootstrap continued. This can occur for LwM2M 1.0 or any client that does not support Discover; it does not establish the client version. The client enforces its own ACLs. Other discovery failures do not trigger this fallback.

## 11. Firmware

### 11.1 Artifacts

| Method | Path | Description |
|---|---|---|
| `POST` | `/v1/firmware` | Create metadata: `name`, `version`, `description`, `labels`. Returns the artifact with `status: "empty"`. |
| `PUT` | `/v1/firmware/{id}/content` | Upload the image, `Content-Type: application/octet-stream`. Optional `Digest: sha-256=...`; a mismatch is 400. Sets `status: "ready"`, `size` and `sha256`. |
| `GET` | `/v1/firmware`, `/v1/firmware/{id}` | List, get |
| `GET` | `/v1/firmware/{id}/content` | Download |
| `PATCH` | `/v1/firmware/{id}` | Change `name`, `description`, `labels` (not `version` or content) |
| `DELETE` | `/v1/firmware/{id}` | 409 `in_use` while an update or job uses it |

```json
{"id": "fw_01J9...", "name": "pump-app", "version": "2.4.1", "size": 412337,
 "sha256": "9f86d0...", "status": "ready", "labels": {"hw": "rev-c"},
 "uris": {"coap": "coap://fw.example.com:5693/fw_01J9...", "coaps": "coaps://...", "https": "https://..."},
 "createdAt": "2026-10-01T12:00:00Z"}
```

`uris` are the pull URIs the server's firmware repository serves the image on (FW-02). In `lwm2md`, ready artifacts advertise enabled CoAP listeners using their explicit bind address, or `-advertise-fw-coap` and `-advertise-fw-coaps` for public origins (including when binding a wildcard address). Wildcard binds without an advertised origin are omitted, as are disabled listeners and non-ready artifacts. The firmware repository path is `/fw/{id}`. The daemon does not currently serve firmware over HTTPS.

### 11.2 Updates

One update per device at a time (409 `update_in_progress` otherwise).

```
POST /v1/devices/{ep}/firmware-updates
{"firmware": "fw_01J9...", "method": "auto", "severity": "mandatory", "maxDeferSeconds": 86400}
```

| Field | Default | Meaning |
|---|---|---|
| `firmware` or `uri` | required | An artifact, or an external Package URI for pull |
| `method` | `auto` | `push` (Block1 Write of /5/0/0), `pull` (write /5/0/1, FW-02) or `auto` (pull when the device lists a protocol we serve in /5/0/8, else push) |
| `severity` | none | `critical`, `mandatory` or `optional` (/5 v1.1) |
| `maxDeferSeconds` | none | Maximum defer period; 0 forbids deferring (/5 v1.1) |
| `autoUpgrade` | `false` | The device installs on download; the server does not Execute /5/0/2 (/5 v1.2) |
| `resume` | `false` | Install a package that is already downloaded, e.g. after a deferral |
| `pushTimeoutSeconds`, `pushAttempts` | 300, 1 | One Block1 transfer's limit and how often a timed-out transfer restarts |
| `pollSeconds` | 30 | Re-read State and Update Result at this interval, for devices whose notifications get lost |

```json
{
  "id": "fwu_01J9...",
  "device": "urn:imei:350000000000001",
  "firmware": "fw_01J9...",
  "method": "pull",
  "uri": "coaps://fw.example.com:5694/fw_01J9...",
  "status": "downloading",
  "deviceState": "downloading",
  "updateResult": {"code": 0, "name": "initial"},
  "progress": {"bytesSent": 131072, "totalBytes": 412337},
  "createdAt": "2026-10-08T10:00:00Z",
  "completedAt": null,
  "outcome": null
}
```

- `status`: `pending` (waiting for the device), `downloading`, `downloaded`, `updating`, `succeeded`, `failed`, `deferred` or `cancelled`.
- `deviceState` is /5/0/3 and `updateResult` is /5/0/5 (FW-04), both by name.
- `progress` is only set for push.
- `outcome`, when finished: `{"objectVersion": "1.1", "added": ["/33000/0"], "removed": []}`. A device whose object set changed re-registers (FW-05).

| Method | Path | Description |
|---|---|---|
| `POST` | `/v1/devices/{ep}/firmware-updates` | Start |
| `GET` | `/v1/devices/{ep}/firmware-updates` | History for the device, newest first |
| `GET` | `/v1/firmware-updates/{id}` | Get |
| `DELETE` | `/v1/firmware-updates/{id}` | Cancel: stops the transfer and resets /5 |

## 12. Device profiles

A profile is what devices of one kind have in common. It is applied on every registration of a device that uses it, idempotently.

```json
{
  "id": "dp_01J9...",
  "name": "Pump controller rev C",
  "observations": [{"paths": ["/3303/0/5700"], "attributes": {"pmin": 60, "pmax": 900}}],
  "attributes": [{"path": "/3/0/9", "attributes": {"lt": 20}}],
  "onRegister": [{"type": "sync-clock"}],
  "timeseries": {"retentionDays": 90, "fromReads": false},
  "bootstrapTemplate": { "...": "a §10.1 config, used for devices that have none" }
}
```

| Field | Meaning |
|---|---|
| `observations` | Observations (`source: "profile"`) established after every registration |
| `attributes` | Write-Attributes sent after every registration |
| `onRegister` | Operations (§6.3 bodies) queued after every registration |
| `timeseries` | Retention, and whether reads also feed the time series |
| `bootstrapTemplate` | The bootstrap config for devices of this profile without their own, with `"server": "self"` and `generate`, so devices of the same kind need no per-device bootstrap setup |

Time-series reads use the shorter nonzero retention period of the device profile and tenant limit (§17.1). A zero period imposes no limit at that level.

`GET/POST /v1/device-profiles`, `GET/PATCH/DELETE /v1/device-profiles/{id}`. Changing a profile applies to devices at their next registration; `POST /v1/device-profiles/{id}/apply` applies it to every registered device now (as a job, §13). Deleting a profile in use is 409.

## 13. Fleet jobs

A job runs one action on many devices, in batches, with a stop rule.

```
POST /v1/jobs
{
  "name": "pump-app 2.4.1 to prod",
  "target": {"selector": "env=prod,hw=rev-c"},
  "action": {"firmwareUpdate": {"firmware": "fw_01J9...", "method": "auto"}},
  "rollout": {"maxConcurrent": 50, "failureThresholdPercent": 5, "startAt": "2026-10-09T01:00:00Z"},
  "ttlSeconds": 604800
}
```

| Field | Meaning |
|---|---|
| `target` | `selector` or `devices` (a list of endpoints). Resolved once, when the job starts. |
| `action` | Exactly one of `operation` (a §6.3 body), `observation` (a §8.1 body) or `firmwareUpdate` (a §11.2 body) |
| `rollout.maxConcurrent` | Devices worked on at the same time |
| `rollout.failureThresholdPercent` | The job pauses itself when this share of finished tasks has failed (after at least 10 tasks) |
| `rollout.startAt` | Scheduled start; default now |
| `ttlSeconds` | Tasks not done by then end as `expired` |

```json
{"id": "job_01J9...", "name": "...", "status": "running",
 "counts": {"total": 1200, "pending": 950, "running": 50, "succeeded": 197, "failed": 3, "expired": 0, "cancelled": 0},
 "createdAt": "...", "startedAt": "...", "completedAt": null}
```

`status`: `scheduled`, `running`, `paused`, `succeeded` (no task failed), `completed_with_failures`, `cancelled`.

| Method | Path | Description |
|---|---|---|
| `POST` | `/v1/jobs` | Create |
| `GET` | `/v1/jobs`, `/v1/jobs/{id}` | List, get |
| `GET` | `/v1/jobs/{id}/tasks` | Per-device tasks: `device`, `status`, and the `operation`, `observation` or `firmwareUpdate` ID. Filter by `status`. |
| `POST` | `/v1/jobs/{id}/pause`, `/resume`, `/cancel` | Cancel stops new tasks and cancels queued operations; running firmware updates finish. |

## 14. Gateway end devices

A LwM2M Gateway (/25, /26) carries end devices that are addressed by a prefix (GW §8.3.1).

`GET /v1/devices/{ep}/end-devices` lists them, from the gateway's registration and /25:

```json
{"items": [{"prefix": "d01", "id": "sensor-0042", "instance": 0,
            "objects": [{"id": 3303, "version": "1.1", "instances": [0]}]}]}
```

Operations, observations and state take `prefix` to address an end device instead of the gateway. Events about an end device carry `prefix`. Before a prefixed Discover, Write, Write-Attributes, Execute, Delete, Read-Composite, Write-Composite, Observe or Observe-Composite, the server reads the gateway's `/25` to verify the prefix; an unknown prefix or an unsuccessful registry read fails the operation without sending the prefixed request. This extra read requires access to `/25`.

## 15. Object models

The registry of object definitions: the OMA objects 0–28 built in, the OMA public registry, and vendor objects a tenant uploads.

| Method | Path | Description |
|---|---|---|
| `GET` | `/v1/models` | List: `{"id": 3303, "name": "Temperature", "urn": "urn:oma:lwm2m:ext:3303", "versions": ["1.0", "1.1"], "class": "oma-ext", "source": "builtin"}`. Filters: `q`, `class`. |
| `GET` | `/v1/models/{id}` | One object, `?version=` (default the latest) |
| `POST` | `/v1/models` | Upload an OMA object XML (`Content-Type: application/xml`); tenant-scoped. 400 with the parse error if invalid. |
| `DELETE` | `/v1/models/{id}/versions/{version}` | Remove an uploaded definition (built-in ones cannot be removed) |

```json
{
  "id": 3303, "version": "1.1", "name": "Temperature", "urn": "urn:oma:lwm2m:ext:3303:1.1",
  "lwm2mVersion": "1.0", "multiple": true, "mandatory": false, "description": "...",
  "resources": [
    {"id": 5700, "name": "Sensor Value", "operations": "R", "type": "float",
     "multiple": false, "mandatory": true, "units": "Cel", "range": "", "description": "..."}
  ]
}
```

`operations` is a combination of `R`, `W` and `E`, as in the OMA XML; `type` uses the names of §7.2, or `none` for executable resources.

## 16. Events

### 16.1 Envelope

Events are CloudEvents 1.0 in JSON structured mode:

```json
{
  "specversion": "1.0",
  "id": "evt_01J9Z0...",
  "source": "/tenants/acme",
  "type": "lwm2m.notification",
  "time": "2026-10-08T10:05:01.120Z",
  "subject": "urn:imei:350000000000001",
  "sequence": "000000000001843921",
  "datacontenttype": "application/json",
  "data": {
    "observation": "obs_01J9...",
    "prefix": null,
    "values": [{"path": "/3303/0/5700", "type": "float", "value": 21.7}]
  }
}
```

`sequence` increases within a tenant and is what replay resumes from. Delivery is at least once: consumers drop duplicates by `id`. Events for one device arrive in order.

### 16.2 Types

| `type` | `data` |
|---|---|
| `lwm2m.device.created`, `.updated`, `.deleted` | `device` (§5.1) |
| `lwm2m.registration.created` | `registration`, `replaced` (the registration this Register replaced, or null) |
| `lwm2m.registration.updated` | `registration`, `changed` (the fields that changed, e.g. `["objects", "address"]`) |
| `lwm2m.registration.deleted` | `registration`, `reason`: `deregistered`, `expired`, `replaced` or `removed` |
| `lwm2m.device.awake`, `lwm2m.device.asleep` | `registrationId` (queue mode, QM-02, QM-03) |
| `lwm2m.notification` | `observation`, `prefix`, `values` |
| `lwm2m.send` | `values`, `format` (C §6.4.6) |
| `lwm2m.observation.updated` | `observation` (§8.1), on every status change |
| `lwm2m.operation.updated` | `operation` (§6.1), on every status change; terminal statuses included |
| `lwm2m.bootstrap.completed` | `session` (§10.3) |
| `lwm2m.firmware-update.updated` | `firmwareUpdate` (§11.2), on every status or device-state change |
| `lwm2m.job.updated` | `job` (§13), on status changes and at most every 10 s for counts |
| `lwm2m.credentials.revoked` | `endpoint` |

### 16.3 Server-Sent Events

`GET /v1/events` streams events as `text/event-stream`; each event's SSE `id` is its `sequence`.

| Parameter | Meaning |
|---|---|
| `type` | Comma-separated types; a trailing `*` matches a prefix (`lwm2m.registration.*`) |
| `device`, `selector` | Restrict to devices |
| `since` | A `sequence` to resume after; the `Last-Event-ID` header does the same |

A resume from a sequence older than the retained history gets an `event: reset` first, then the retained events from the oldest on. A stream that falls behind the retained history gets the same. The stream sends a comment every 15 s to keep proxies open.

`GET /v1/devices/{ep}/events` is the same history as a paged list (newest first, filter `type`), for activity views.

Events are kept for the tenant's retention (§17.3, default 7 days). The in-memory store also caps their number and size and drops the oldest first ([configuration](config.md#in-memory-event-log)); a paged list then ends at the oldest event left.

### 16.4 Webhooks

```
POST /v1/webhooks
{"url": "https://example.com/hooks/lwm2m", "types": ["lwm2m.notification", "lwm2m.registration.*"], "selector": "env=prod"}
```

The response includes `secret` once. Each delivery is a `POST` of one event, signed per the Standard Webhooks spec: headers `webhook-id` (the event ID), `webhook-timestamp`, `webhook-signature: v1,<base64 HMAC-SHA256 of id.timestamp.body>`.

- Any 2xx is success. Anything else, or no answer in 10 s, is retried with exponential backoff for 24 h.
- A webhook that has failed for 3 days is disabled (`status: "disabled"`, event `lwm2m.webhook.disabled`).
- Deliveries for one device are made in order: a failing event holds back later events for that device on that webhook.

| Method | Path | Description |
|---|---|---|
| `POST`, `GET` | `/v1/webhooks` | Create, list |
| `GET`, `PATCH`, `DELETE` | `/v1/webhooks/{id}` | Get, change (`url`, `types`, `selector`, `status`), delete |
| `POST` | `/v1/webhooks/{id}/rotate-secret` | New secret; the old one stays valid for 24 h |
| `POST` | `/v1/webhooks/{id}/test` | Send a `lwm2m.webhook.test` event |
| `GET` | `/v1/webhooks/{id}/deliveries` | Attempts: event, time, HTTP status, latency, error |
| `POST` | `/v1/webhooks/{id}/deliveries/{deliveryId}/retry` | Re-send one |

The in-memory delivery log retains at most 1,000 attempts per webhook.
Each record's `attempt` is a 1-based per-event ordinal for that webhook,
assigned when the attempt is recorded. It includes manual and automatic retries
and remains accurate when older records are evicted. Per-event counters are
retained until the webhook is deleted, and may grow with distinct events.
Deleting a webhook removes its history, and attempts completing after deletion
are not recorded. In-memory histories are lost on restart.

A message bus sink (MQTT, NATS, Kafka) for the same events is deployment configuration, not API.

## 17. Tenants, access and settings

### 17.1 Tenants

`platform` scope only. A single-tenant install has `default` and needs none of this.

| Method | Path | Description |
|---|---|---|
| `POST`, `GET` | `/v1/tenants` | Create (`id`, `name`, `limits`), list |
| `GET`, `PATCH`, `DELETE` | `/v1/tenants/{id}` | `status: "suspended"` refuses the tenant's API calls and device registrations; `DELETE` removes all of its data |

`limits`: `devices`, `operationsPerMinute`, `eventsPerSecond`, `firmwareStorageBytes`, `timeseriesRetentionDays`. Going over a limit is 429 on the API and a refused registration on the device side.

For time series, a positive `timeseriesRetentionDays` caps the device profile's retention at that many days; zero imposes no tenant cap. Reads exclude older points. The built-in memory and SQLite stores prune expired points for the device when its time series is read; they do not run a background retention sweep. Custom stores may implement the optional pruning interface.

`GET /v1/tenants/{id}/usage`: device count, registered count, operations and events per day, and current firmware content storage bytes.

The current native API returns `{"devices":0,"registered":0,"daily":{"2026-01-01":{"operations":0,"events":0,"activeDevices":0,"firmwareBytesDelivered":0}},"storage":{"firmwareBytes":0}}`. `daily` is keyed by UTC date and counts retained operation records and retained event records. `activeDevices` counts distinct non-empty device endpoints with retained registration-created, registration-updated, notification or send events on that day. Event retention can make historical counts incomplete; days without any retained event, operation or recorded delivery are omitted. The daemon records send events, so a send alone can make a device active on that day. `firmwareBytesDelivered` counts bytes accepted by the HTTP response writer for native firmware content downloads, including repeated downloads. It excludes CoAP block-wise delivery. SQLite stores retain counts across restarts; the default in-memory handler and custom firmware stores without delivery accounting lose them on handler restart. `storage.firmwareBytes` is the current tenant total of firmware content bytes, not a daily count. Registered includes sleeping devices with a current registration. `limits.devices` and `limits.operationsPerMinute` use zero for unlimited; the latter counts accepted operations in the preceding rolling minute. API quota checks are serialized per handler, not across multiple server processes or other writers; they are not a distributed quota mechanism.

### 17.2 API keys

| Method | Path | Description |
|---|---|---|
| `POST` | `/v1/api-keys` | `{"name": "erp sync", "scopes": ["devices:read"], "expiresAt": "..."}`; the response has `token` once |
| `GET` | `/v1/api-keys` | List: `id`, `name`, `scopes`, `createdAt`, `expiresAt`, `lastUsedAt` |
| `DELETE` | `/v1/api-keys/{id}` | Revoke at once |

### 17.3 Settings

`GET/PATCH /v1/settings`, per tenant:

```json
{
  "registration": {"autoCreateDevices": false, "allowNoSec": false, "defaultProfile": null},
  "queueMode": {"smsWakeUp": false},
  "operations": {"defaultTtlSeconds": 86400},
  "events": {"retentionDays": 7},
  "registrationProfiles": {"oma:1": [{"id": 3, "version": "1.2"}, {"id": 3303}]}
}
```

| Setting | Meaning |
|---|---|
| `registration.autoCreateDevices` | Create a device for an unknown endpoint that authenticates through a trust anchor, or over NoSec when allowed (§5.2) |
| `registration.allowNoSec` | Accept NoSec registrations at all (REG-06). Only one tenant of a deployment can take unknown NoSec endpoints. |
| `queueMode.smsWakeUp` | Wake sleeping devices by SMS when operations queue (T §6.6) |
| `registrationProfiles` | Pre-configured LwM2M Profile IDs and their object lists (PROF-04). Not to be confused with device profiles (§12). |

### 17.4 Audit log

`GET /v1/audit-log` (scope `admin`): every API call that changes something.

```json
{"id": "aud_...", "time": "...", "actor": {"kind": "user", "id": "user_123", "name": "ana@example.com"},
 "action": "operation.create", "resource": "/v1/devices/urn:imei:.../operations/op_...",
 "status": 202, "ip": "198.51.100.4", "requestId": "abc-123", "summary": {"type": "execute", "path": "/3/0/4"}}
```

Secrets never appear in `summary`. Successful recognized mutation paths are recorded as resource paths; failed or unrecognized paths are recorded as `/[redacted]` because path segments may contain credentials. Do not use secrets as resource identifiers. Filters: `actor`, `action`, `resource`, `from`, `to`, `requestId` (exact match, 1–128 characters from `[A-Za-z0-9._-]`).

When present, `requestId` matches the `X-Request-Id` response header and access-log request ID; older entries may omit it.

## 18. Server

| Method | Path | Auth | Description |
|---|---|---|---|
| `GET` | `/v1/info` | any token | Version, LwM2M versions served, capabilities, device-facing URIs, server certificate |
| `GET` | `/v1/openapi.json` | none | The OpenAPI 3.1 document |
| `GET` | `/healthz` | none | The process is alive |
| `GET` | `/readyz` | none | Listeners are up and the stores are reachable |
| `GET` | `/metrics` | configurable | Prometheus: registrations, handshakes, retransmissions, queue depth, operation latency, webhook backlog |

`lwm2m_coap_retransmissions_total{direction="inbound"}` counts server-observed
duplicate inbound UDP and DTLS CON message IDs per peer within the default
247-second exchange lifetime. A bounded 65,536-entry LRU tracker can evict
entries early, so this count can differ from go-coap's internal cache hits.
Outbound retransmissions are not currently observable and are not exported.

```json
{
  "version": "0.4.0",
  "lwm2mVersions": ["1.0", "1.1", "1.2"],
  "capabilities": {"bootstrap": true, "firmware": true, "timeseries": true, "est": false, "oscore": true},
  "endpoints": {
    "server": {"coap": "coap://lwm2m.example.com:5683", "coaps": "coaps://lwm2m.example.com:5684", "coaps+tcp": "coaps+tcp://lwm2m.example.com:5684"},
    "bootstrap": {"coaps": "coaps://bs.example.com:5784"},
    "firmware": {"coaps": "coaps://fw.example.com:5694"}
  },
  "serverCertificate": "-----BEGIN CERTIFICATE-----..."
}
```

In `lwm2md`, device-facing server URIs are advertised only when explicitly set with `advertise-coap` or `advertise-coaps` and their corresponding listener is enabled. Bind addresses are not advertised automatically. The optional `serverCertificate` is returned only when `server-certificate` names a public PEM certificate chain. Together with the separate `server-key` path, this pair also configures the DTLS server certificate; see [configuration](config.md) for prerequisites.

## Appendix A. Coverage of the Go API

Every exported operation of the server packages, and where the API exposes it.

| Go | API |
|---|---|
| `server.Read`, `ReadComposite` | `read` operation |
| `server.Write`, `WriteComposite` | `write` operation |
| `server.Execute` | `execute` operation |
| `server.Create`, `Delete`, `Discover` | `create`, `delete`, `discover` operations |
| `server.WriteAttributes` | `write-attributes` operation |
| `server.Observe`, `ObserveComposite` | `POST /devices/{ep}/observations` |
| `server.ChangeObservationAttributes` | `PATCH /observations/{id}` |
| `server.CancelObservation` | `DELETE /observations/{id}` |
| `server.Observations` | `GET /devices/{ep}/observations` |
| `server.ReadACL`, `SetRights` | `read-acl`, `set-rights` operations |
| `server.SetLifetime`, `SetBinding`, `SetPreferredTransport`, `SetProfileHashAlgorithm` | `set-*` operations |
| `server.AdvertiseVersions`, `SyncClock`, `TriggerUpdate`, `TriggerBootstrap`, `Disable` | Operations of the same names |
| `server.Do` | `raw` operation |
| `server.Store` (`ByEndpoint`, `All`) | Devices and registrations |
| `server.RemoveRegistration` | `DELETE /devices/{ep}/registration` |
| `server.Security`, `RevokeSecurity` | `/devices/{ep}/credentials` |
| `server.Awake` | `registration.awake`, device status `sleeping` |
| `Config.OnEvent` (all event types) | Events (§16) |
| `Config.OnQueued` | `settings.queueMode.smsWakeUp` |
| `Config.Authorize` | Credentials, trust anchors, `settings.registration` |
| `Config.Profiles` | `settings.registrationProfiles` |
| `transport/coap` `OSCORE.Put` | `credentials.oscore` |
| `bootstrap.ConfigStore` | `/devices/{ep}/bootstrap` |
| `bootstrap.Server.Security`, `OSCORE.Put` | `/devices/{ep}/bootstrap/credentials` |
| `bootstrap.Config.OnSession` | `/devices/{ep}/bootstrap/sessions`, `lwm2m.bootstrap.completed` |
| `bootstrap.Server.MountEST` | `/est` |
| `fota.Manager.Run`, `Cancel` | `/devices/{ep}/firmware-updates` |
| `fota.Manager.Reset` | `firmware-reset` operation |
| `fota.Manager.Protocols` | Read `/5/0/8`; used by `method: auto` |
| `fota.FileServer.Add`, `Remove` | `/firmware` artifacts |
| `gateway.Client` (all methods), `ParseDevices` | `prefix` on operations, `/devices/{ep}/end-devices` |
| `model.Registry.Register`, `Get`, `Versions` | `/models` |

Not exposed, because they are for transport bindings or the process: `HandleUplink`, `Registered`, `KnownObservation`, `Wake`, `Close`, `Config`, the `Listen*` methods.

## Appendix B. Server implementation status

Status against main at `b72372431f0734173fd9c28c0f84d18280aa0927`. The links identify merged work; the referenced files show the implementation or tests.

- **Shipped: SQLite persistence.** Device metadata, operations, events, settings, observations, bootstrap configs and firmware content have SQLite implementations ([#35](https://github.com/fiumaralabs/lwm2m/pull/35), [#37](https://github.com/fiumaralabs/lwm2m/pull/37), [#45](https://github.com/fiumaralabs/lwm2m/pull/45), [#55](https://github.com/fiumaralabs/lwm2m/pull/55), [#69](https://github.com/fiumaralabs/lwm2m/pull/69), [#398](https://github.com/fiumaralabs/lwm2m/pull/398), [#402](https://github.com/fiumaralabs/lwm2m/pull/402)). OSCORE credentials are persisted by [#445](https://github.com/fiumaralabs/lwm2m/pull/445). See `store/sqlite/`.
- **Shipped: PostgreSQL persistence** (status at `cf090a2`). With `-store=postgres:<dsn>`, `lwm2md` uses PostgreSQL for everything it can keep in SQLite, including bootstrap, OSCORE, firmware, jobs, models, profiles, EST and audit ([#928](https://github.com/fiumaralabs/lwm2m/pull/928), [#933](https://github.com/fiumaralabs/lwm2m/pull/933)). Registrations need `-registration-store=postgres` as well; both flags default to memory. The [admission hook](#appendix-d-admission-hook) works with PostgreSQL too ([#957](https://github.com/fiumaralabs/lwm2m/pull/957)). See `cmd/lwm2md/main.go` and `store/postgres/`, and [self-hosting PostgreSQL](SELF-HOSTING.md#postgresql) for limits.
- **Shipped: device registry.** Device metadata can exist independently of a registration and is stored with a tenant and labels ([#35](https://github.com/fiumaralabs/lwm2m/pull/35), `store/sqlite/001_devices.sql`).
- **Shipped: API keys and scopes.** Tenant-scoped API keys and their SQLite storage are available ([#10](https://github.com/fiumaralabs/lwm2m/pull/10), [#20](https://github.com/fiumaralabs/lwm2m/pull/20), [#58](https://github.com/fiumaralabs/lwm2m/pull/58), `apiv1/auth.go`).
- **Shipped: JWT validation.** Embedders can opt in using `apiv1.NewJWTValidator` and `Options.JWT`, with static or HTTP JWKS and role-to-scope mapping ([#733](https://github.com/fiumaralabs/lwm2m/pull/733), `apiv1/jwt.go`). The daemon supports JWT configuration ([#735](https://github.com/fiumaralabs/lwm2m/pull/735), `cmd/lwm2md/jwt_config.go`, `cmd/lwm2md/config.go`). Use HTTPS for remote JWKS outside trusted local tests.
- **Shipped: durable operation records and recovery.** SQLite stores operations and recovery snapshots; the executor recovers queued work ([#37](https://github.com/fiumaralabs/lwm2m/pull/37), [#29](https://github.com/fiumaralabs/lwm2m/pull/29), `operations/recover.go`).
- **Open: unconditional queue survival.** A raw queue-mode request is dropped when its registration ends (`server/queue.go:10-12`). On recovery, a queued operation with `whenOffline: reject` is dropped if no registration exists (`operations/recover.go:100-106`).
- **Shipped: event log and delivery.** Tenant event history is stored in SQLite and feeds SSE and webhook delivery ([#18](https://github.com/fiumaralabs/lwm2m/pull/18), [#45](https://github.com/fiumaralabs/lwm2m/pull/45), [#47](https://github.com/fiumaralabs/lwm2m/pull/47), `apiv1/events.go`).
- **Shipped: persistent observations.** Observation intent is stored and re-established across registration changes and restarts ([#69](https://github.com/fiumaralabs/lwm2m/pull/69), [#72](https://github.com/fiumaralabs/lwm2m/pull/72), `apiv1/observation_delivery_test.go`, `cmd/lwm2md/observations_restart_test.go`).
- **Shipped: gateway prefixes.** Management, create, composite and observation routes support prefixes ([#355](https://github.com/fiumaralabs/lwm2m/pull/355), [#366](https://github.com/fiumaralabs/lwm2m/pull/366), [#376](https://github.com/fiumaralabs/lwm2m/pull/376), [#394](https://github.com/fiumaralabs/lwm2m/pull/394), `apiv1/observations.go`).
- **Shipped: identity modes.** `server.Identity` includes OSCORE and broker modes ([#367](https://github.com/fiumaralabs/lwm2m/pull/367), [#374](https://github.com/fiumaralabs/lwm2m/pull/374), `server/identity.go`).
- **Shipped: state, time series, profiles, jobs and audit.** These have API or storage implementations ([#54](https://github.com/fiumaralabs/lwm2m/pull/54), [#397](https://github.com/fiumaralabs/lwm2m/pull/397), [#80](https://github.com/fiumaralabs/lwm2m/pull/80), [#84](https://github.com/fiumaralabs/lwm2m/pull/84), [#123](https://github.com/fiumaralabs/lwm2m/pull/123), [#271](https://github.com/fiumaralabs/lwm2m/pull/271), [#79](https://github.com/fiumaralabs/lwm2m/pull/79)). See `store/sqlite/` and `apiv1/jobs_runner.go`.

## Appendix C. Open questions

1. **Endpoint names unique per deployment.** This design assumes it, since the endpoint name is the registration key on the CoAP side. Per-tenant uniqueness would need a tenant-specific device-facing URI (hostname or SNI per tenant).
2. **Time series in the server.** This design puts them in `lwm2md`, with a pluggable store, so self-hosted users get history too. The alternative is to keep `lwm2md` stateless about telemetry and let consumers store events.
3. **Large integers.** Numbers within ±(2^53−1), decimal strings outside. The alternative is always strings for `integer` and `unsigned`: exact everywhere, but awkward for the common case.
4. **Gateway end devices as devices.** Here they are addressed by `prefix` on their gateway. Making them first-class devices (own labels, profiles, state) is cleaner for fleets of sensors behind gateways, at the cost of IDs like `{gateway}/{prefix}`.

## Appendix D. Admission hook

The optional hook is off by default. Without explicit configuration the
server makes no outbound admission requests. With the hook enabled, Register
obtains a decision for a new authenticated identity. Registrations restored at
startup are allowed to Update and Send. Notifications from identities not in
the admitted set are ignored before effects (a notification is a response,
not a request to which 4.03 can be sent). Identities with admission records
are not re-decided. Admitted identity keys and restored registrations are
loaded into memory at startup and updated after admission commits, so ingress
checks do not query the database. Restored NoSec registrations may re-register only
from their original source address; new NoSec registrations are not admitted by
the hook. A source address is not an authenticated identity and can be spoofed;
use a secure transport when this distinction matters.

The Register gate uses tenant `default` and a hash of the security mode,
endpoint and authenticated credential as the identity key. It commits the
registration effect and admission receipt together in SQLite or PostgreSQL. Existing
admissions receive an `existing_admission` receipt without a new policy
request. If the startup binding transaction fails, the failure is logged and
restored authenticated registrations remain available in that process: their
re-registration commits without a policy request or admission receipt. On the
next startup the server retries creating the durable bindings. See
[`admission_register.go`](../cmd/lwm2md/admission_register.go)
and [`admission_register_test.go`](../cmd/lwm2md/admission_register_test.go).
The admission client persists pending exchange bindings; retrying the same
exchange after reopening the store preserves its request body, as tested in
[`pending_restart_test.go`](../admission/pending_restart_test.go). This does
not establish automatic recovery of every Register retransmission after a
server restart.

The enabled hook also writes tenant-scoped `admission_uplink_receipts` for
validated Send and successful, decodable Notify values on known observations
from admitted authenticated identities. Rows contain an ID, tenant and identity
keys, operation, acceptance timestamp, receipt kind and a hashed
peer/MID exchange key; no payload, decision or reservation is stored. The daemon
currently uses tenant `default`. Update, ordinary responses, initial Observe
responses, stale/invalid notifications and restored NoSec exceptions are not
message-accounting receipts. Without the hook the recorder is absent.

`GET /v1/uplink-receipts` requires `devices:read` and lists only the
authenticated tenant's receipts in insertion order, oldest first. `limit`
defaults to 50 and accepts 1 through 500. The response has `items` and an
opaque `nextCursor`; pass that cursor as `cursor` to continue or poll, even
after an empty page. Each item contains an opaque `id`, `identity_id`, `endpoint`,
`operation`, `accepted_at`, `kind`, and `payload_bytes`. The latter is the
length in bytes of the accepted Send or Notify application payload, excluding
CoAP headers and transport overhead. Retransmissions do not add another receipt.
Older receipts have `payload_bytes: 0`; this does not establish that their
original payload was empty. Firmware transfer blocks are not counted. The receipt ID remains the same when a
pending receipt is upgraded and across store restarts. The endpoint is retained
after device deletion; it is null for identities whose endpoint was not recorded. A cursor is
tenant-bound. Invalid cursors and
limits return 400 problem+json. When the admission hook and receipt recorder
are disabled, the endpoint returns 404 problem+json and `/v1/info` reports
`uplink_receipts: false`; when enabled it reports true.

The response also includes `streamEpoch` and `retentionFloor`, the inclusive
sequence boundary before which a cursor cannot resume. A cursor below that floor
returns 409 `cursor_gap`; a cursor from another store epoch, an unknown cursor
position, or a legacy pre-epoch cursor returns 409 `cursor_reset`. On either
response, consumers must mark the affected history incomplete and restart their
reconciliation. A new
query starts after the floor. The floor defaults to zero and no automatic
receipt pruning is implemented; any future pruner must advance it atomically
with deletion. When an `existing_admission` receipt is followed by a completed
effect within the deduplication window, it moves to a new feed position as an
`effect_completed` receipt with its original acceptance timestamp. A previous
cursor remains valid, and polling it returns the completed record. Consumers
may see both states if they read before and after the upgrade.
Receipt and effect persistence are not atomic. A receipt lookup failure can
allow an effect after a gap is recorded, so cursor continuity alone does not
prove complete accepted-effect coverage or settlement readiness.

A datagram MID (including zero) with a persisted receipt is deduplicated for
247 seconds from its first acceptance, across restart, within its tenant,
identity and transport peer. Reuse after that boundary creates a new receipt;
bindings without MIDs do not use this deduplication. The daemon's effect
recorder checks for a receipt,
runs the Send or Notify effect, then attempts to record the receipt. On a
lookup failure, it permits the effect only after persisting a gap; failure to
persist the gap rejects the operation before the effect. When the effect itself
fails, a Send is answered with 5.03 and a Notify is not acknowledged, also
without the admission hook, so the device can send the values again; no receipt
is recorded and the gap has the reason `effect_failed`. A completed-receipt
write failure occurs after the effect and returns an error, so the effect can
have run without a receipt. The process-local
`lwm2m_admission_receipt_persist_failures_total` counter tracks persistence
failures. Receipts can therefore undercount effects. A retry after an effect
but before its receipt is committed can repeat the effect, including after a crash. Older
`existing_admission` receipts do not prove an effect ran: a retransmission
replays the effect and records an `effect_completed` receipt. This can repeat
effects that had already run under the older ordering.

The separate `RecordUplink` path retries receipt writes at most three times with
a five-second SQLite context. On failure it rejects Send with Service Unavailable
and returns an error for Notify without applying its effect. Receipt writes
before the recoverable run range are rejected. SQLite `RecordUplink` checks the context
while waiting for its mutex and after acquiring it. Neither this context nor the
effect recorder's context bounds the entire handler, including its earlier lock
wait. Notify's CoAP acknowledgement may precede receipt persistence.

These failures do not disconnect or re-decide an admitted identity. Effects and
receipts are not committed atomically, and a receipt does not establish completion
of downstream asynchronous state/history/event projection.

### Uplink receipt gaps

`GET /v1/uplink-receipt-gaps?from=<RFC3339>&to=<RFC3339>` requires
`devices:read` and returns `items` containing `from`, `to`, and `reason` for
the authenticated tenant's gaps overlapping the requested window. Both bounds
are inclusive. The maximum window is 31 days; both timestamps must be representable
as Unix nanoseconds. Missing, repeated, unknown, invalid, or reversed parameters
return 400 problem+json. If the receipt store does not support gaps, the endpoint
returns 404 problem+json. Recovery from an unclean shutdown records a run-wide gap
from the abandoned run's start through recovery, visible to every tenant, even
ones created later. Pending receipt-write failures are also visible while the
process is running. If pending failures remain at shutdown, the next startup
records a run-wide gap. An empty list does not prove receipt completeness.

### Uplink receipt coverage

`GET /v1/uplink-receipt-coverage?from=<RFC3339>&to=<RFC3339>` requires
`devices:read`. It returns `from`, `to`, `complete`, `watermark`, and `reason`
for the authenticated tenant. The window is `[from,to)`; receipt gaps have
inclusive endpoints. Coverage is complete only when the interval starts at or
later than the persisted coverage start, the persisted watermark reaches at
least `to` plus the 247-second receipt deduplication window, no in-flight
uplink can upgrade a receipt accepted before `to`, and no recorded gap overlaps
the interval. Without the live server's in-flight state, coverage remains
incomplete. The finality checks are evaluated at read time; persisted watermarks
need no migration. Retransmissions after the deduplication window are new
receipts, not back-dated upgrades. Subject to the gap limitation below, after
coverage is complete no later receipt or upgrade has `accepted_at` inside the
window unless a gap is recorded. Reasons are
`before_coverage_start`, `watermark_not_reached`, `receipt_gap`, or an empty
string when complete. The validation and 31-day limit match the gaps endpoint.
Unsupported stores return 404. The watermark is persisted periodically and may
lag the latest completed uplink. It survives restart and never moves backwards.
Coverage reflects recorded gaps only. Close/reopen tests cover Notify with a
MID for lookup, effect, completed-receipt write, pending-cleanup failures and
lock timeout; they also cover gap publication before and after a concurrent
commit snapshot. These tests are not exhaustive crash proofs.
Receipt-write failure publication before clean close is tested with a previously
advanced run, and a write started after clean close is rejected. Receipt writes
before the durable run start less the deduplication window are rejected when
the run can be inspected; failure to acquire the store lock may still publish
an in-memory gap alongside an error. Callers must not apply or acknowledge an
effect on that error. The secure daemon advances its run before applying an
effect, and legacy Notify rejects a recorder error. A custom caller that applies
an effect after a receipt-write lock error can lose its in-memory-only gap across
an unclean restart. Such callers remain outside the coverage guarantee; see
[#588](https://github.com/fiumaralabs/lwm2m/issues/588). These tests do not prove
every crash ordering; coverage is not a standalone guarantee of complete
accepted-effect coverage.

The rest of this appendix describes the proposed contract, not a claim that
all paths or capabilities are implemented. The fixtures in
[`paths.json`](../admission/testdata/paths.json) describe the intended
boundary; they do not demonstrate enforcement.

### Decision exchange

The proposed policy service endpoint is `POST /v1/admission-decisions`. The
request contains `tenant_id`, `identity_id`, `exchange_id`, `operation`,
`request_fingerprint` and `observed_at`, with optional non-secret `context`.
The exchange ID is an opaque unique idempotency key created before dispatch,
bound to the tenant, identity and canonical authenticated exchange digest.
Retries and logical retransmissions preserve the ID and fingerprint across
restart. Reuse with a different binding is rejected; identical retries return
the same decision and reservation.

The response echoes `tenant_id`, `identity_id`, `exchange_id` and
`request_fingerprint` and supplies `decision` (`allow` or `deny`),
`decision_id`, `issued_at` and `expires_at`. It may also include
`reservation_id`, `reason_code` and `retry_after`. Validate all bindings,
enumerations, timestamps and authentication before use. Missing, malformed,
mismatched or expired responses are invalid and never authorize admission.
Concurrent reservations for new identities must be atomic at the service.
An allow alone is not evidence that the exchange was accepted.

### Signed wire protocol

The proposed exchange uses HTTPS with certificate and hostname verification.
Send only to the configured `POST /v1/admission-decisions` endpoint; do not
follow redirects. TLS protects the method and path, which are not included in
the signature. Authenticate both directions with the following Standard
Webhooks v1 scheme. Use distinct request and response secrets, dedicated to
this protocol and peer, to prevent reflection and cross-protocol replay.

Each HTTP request and response carries these headers (names are
case-insensitive):

- `webhook-id`: the body `exchange_id`, unchanged across retries.
- `webhook-timestamp`: decimal Unix seconds, without whitespace. The response
  must echo the exact timestamp of the request attempt it answers.
- `webhook-signature`: one or more space-separated `v1,<signature>` entries.
  Each signature is standard padded Base64 of HMAC-SHA256 over the exact bytes
  `<webhook-id>.<webhook-timestamp>.<body>`. The body is the raw HTTP body as
  sent, not reserialized JSON. Sign the response body in the same way.

A configured secret is `whsec_<base64>`, with standard Base64 decoding to a
nonempty key. Resolve secrets through configuration, such as a file path or
an environment variable name. Do not log or echo secret values or sensitive
bodies. Maintain a configured list of accepted secrets per direction for
rotation; senders may include one signature per active secret and receivers
accept any valid v1 signature under any accepted secret. Compare MACs in
constant time. Unknown signature versions do not count as valid.

Check the timestamp against the receiver's clock, allowing a configurable
window of five minutes by default in either direction. Reject missing,
malformed, stale or future-outside-window timestamps, IDs, signatures and
bodies. For each attempt the client validates the response ID and timestamp
against that attempt, verifies its signature, and checks the echoed body
bindings and decision expiry before use. A retry retains the exchange ID,
fingerprint and body binding, but may use a fresh timestamp and signature.
A response whose timestamp differs from the current attempt is rejected.
Attempts using the same ID and timestamp have the same response binding and
must return the same decision.

The service persists the exchange ID and its tenant, identity and request
fingerprint binding across retries and restarts. A repeated ID with a changed
binding or changed request body is rejected. An identical retry returns the
same decision and reservation, signed for that attempt. The client must not
apply a decision twice or accept it for another exchange. A valid signature
alone is not authorization: the service must authorize the authenticated
request peer for the tenant and operation. Any authentication, authorization,
integrity or replay failure fails closed. The deterministic signing examples
in `admission/testdata/signing.json` are test keys, not credentials.

Deployment configuration must bound timeout, retry count, backoff, replay
window and any cache lifetime. Retries reuse the exchange binding. The default
availability policy denies a new admission on timeout or exhausted retries
with CoAP **5.03 Service Unavailable** and a bounded `Max-Age` retry hint,
not an authentication failure. A valid denial uses the same retryable response.
A cached allow may only apply to its exact authenticated, unexpired,
unsuperseded tenant, identity, fingerprint and decision. It cannot alter an
existing admission. An explicitly configured availability fallback, if
implemented, cannot bypass authentication, invalid decisions or durable
receipt requirements.

### Durable acceptance evidence

The fail-open Send/Notify receipts implemented above do not satisfy the
following stronger proposed completeness contract during storage failures.

The proposed contract would give each authenticated accepted Register,
Update, Send or Notify a durable exchange ID and receipt, including subsequent exchanges of
already-admitted identities. A subsequent receipt is marked
`existing_admission` and has no decision or reservation ID. Admission state,
accepted effects and the receipt must commit atomically before acknowledgement
or exposure. If that boundary cannot be guaranteed, the hook must not be
implemented on that ingress path. Storage failure cannot be treated as
accepted evidence or used to disconnect or re-decide an admitted identity.

A future authenticated receipt query must enforce tenant authorization,
provide bounded cursor pagination and at-least-once replay, and make retention
gaps explicit. Exchange lookup distinguishes `pending`, `accepted` with a
receipt, and `terminal_not_accepted`. Unknown, unavailable or expired data is
not proof of terminal rejection. Reservations are finalized idempotently from
accepted receipts and released only on authoritative terminal rejection.
Unresolved outcomes require reconciliation; absence of evidence is not an
outcome.
