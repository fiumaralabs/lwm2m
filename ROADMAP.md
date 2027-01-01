# Roadmap

Where the project stands and what is left to make it a feature-complete, production-grade LwM2M Server and Bootstrap-Server.

## Where we are

- **Spec coverage:** 280 requirement rows in `spec/`: 273 from OMA LwM2M 1.0.2, 1.1.1 and 1.2.2 (Core and Transport) and 7 from RFC 7252 and RFC 7959. 273 are proven by tests (`// Proves:`, enforced by `TestSpecCoverage`), 4 are informative (no implementable behaviour, reason in `spec/coverage-informative.txt`), 3 are not supported (reason in `spec/coverage-unsupported.txt`) and none are pending. The 3 are all raw public keys (RPK): optional for a 1.2 Server, required by 1.1.1, and a known gap for the Bootstrap-Server, where 1.1 and 1.2 require it. Every proving test was audited with mutation checks.
- **Interop:**
  - The Zephyr LwM2M interop suite passes 66/66, unchanged, against `lwm2md`.
  - Anjay 3.15, Anjay Lite and Wakaama pass in CI (`interop/peers`).
- **Transports:** CoAP over UDP, DTLS 1.2 and 1.3 (PSK, X.509, CID), TCP, TLS over TCP (X.509 only, incl. TLS 1.3) and WebSockets; MQTT, HTTP, SMS (incl. Secured mode), NIDD and LoRaWAN.
- **Security:** OSCORE (with Echo and Appendix B.2), EST, COSE.
- **Other:** gateway objects, access control, FOTA, a Leshan-compatible REST API.
- **Dependencies:** upstream `pion/dtls/v4` (v4.0.4), no forks.

What each release contains is in [CHANGELOG.md](CHANGELOG.md).

---

## v1.0

The scope is the [v1.0 milestone](https://github.com/fiumaralabs/lwm2m/milestone/8). Before v1.0 the Go API and the configuration may change between minor versions.

| Item | Issue |
|---|---|
| **Real devices.** On an nRF9151 DK over LTE-M, NoSec and DTLS-PSK registration, Observe/Notify and queue-mode wake passed. Still to do from `interop/REAL-DEVICE.md`: bootstrap and firmware updates (both untested on hardware), CID, NAT rebind and session resumption. Turn the passing checks into a repeatable script. | [#951](https://github.com/fiumaralabs/lwm2m/issues/951) |
| **DTLS session resumption**, opt-in, with a durable store so clients can resume after a restart. | [#474](https://github.com/fiumaralabs/lwm2m/issues/474), [#523](https://github.com/fiumaralabs/lwm2m/issues/523) |
| **DTLS 1.3:** fall back to certificate authentication when an offered PSK identity is unknown. | [#968](https://github.com/fiumaralabs/lwm2m/issues/968) |
| **Admission pool:** reserve capacity for uplink receipts, and test a retry after a timeout during the commit. | [#967](https://github.com/fiumaralabs/lwm2m/issues/967) |
| **Firmware content:** release the usage lock after a failed read. | [#966](https://github.com/fiumaralabs/lwm2m/issues/966) |

---

## After v1.0

None of this blocks v1.0. Priorities: **P1** needed for larger production deployments; **P2** depth, polish, wider interop.

### Upstream pion/dtls and go-coap (optional)

The first two patches will not be submitted upstream for v1.0; the drafts stay on our fork.

| Item | What it would add | Status | Next step |
|---|---|---|---|
| RFC 7250 raw public keys in pion/dtls | RPK mode: SEC-03, SEC-09 and the Bootstrap-Server gap BS-10 | Not submitted. Draft: fiumaralabs/dtls#1 (branch `rfc7250-raw-public-keys`) | If RPK is needed: review, rebase on pion main, discuss API shape with maintainers, submit. Then re-enable RPK (`server.ErrRPKUnsupported` goes away), restore the RPK tests and OpenSSL RPK interop |
| `unknown_psk_identity` (115) alert | A clearer alert for the client than `internal_error` (80). RFC 4279 makes sending it a MAY; no requirement waits for it | Not submitted. Draft: fiumaralabs/dtls#2 (branch `unknown-psk-identity-alert`) | Same; then `TestDTLSAlerts` asserts 115 |
| DTLS 1.3 external PSK and PSK with PFS | PSK clients over DTLS 1.3; TLS13-05 features beyond certificates | In pion v4.0.4, which we use: the DTLS listeners accept an external PSK over 1.3 (`TestDTLS13ExternalPSKIdentity`), but /0/x/22 does not offer it | Decide how to offer it for DTLS only (the TCP/TLS binding has no external PSK), then extend `SupportedTLS13Features` and add tests |
| go-coap on pion/dtls v4 | Drop the indirect pion/dtls v3 dependency and parts of `internal/dtlscoap` | go-coap v3 depends on pion v3 | Propose a go-coap PR (or follow theirs) |
| Our port-reuse pion patch | Upstream value only; we re-implemented it in our code | Branch `new-handshake-same-address` in the fork | Offer upstream; #253 (similar) was declined before |

Pion's contribution policy applies: the submitter reviews and explains the code and writes PR descriptions in their own words. Reviewer notes are in `interop/upstream-pion.md`.

### Wider interop (P1)

- **P1: more real devices.** Beyond the nRF91 DK in v1.0: a Zephyr+mbedTLS board and other modems, as a recurring test.
- **P1: full OMA ETS automation.** `spec/ets-1.2.md` lists 155 ETS INT 1.2 cases; the Zephyr suite automates 60. Script the rest with `testclient` as the peer, starting with the 1.2-only cases (Profile ID int-110/111, Bootstrap-Pack int-11/12, attributes in Observe int-312/313, Discover depth int-264/266) and the multi-server cases. Needs ETS fixtures: a test CA, DNS names and a second server instance.
- **P1: interop for transports with no open-source peer.** OSCORE, EST, DTLS 1.3, MQTT, HTTP, SMS, NIDD, LoRaWAN and the gateway objects are proven only against our own `testclient`. So are TLS over TCP and WebSockets, which `interop/peers` does not cover. Track commercial or new clients (Anjay commercial OSCORE/EST, modem LwM2M clients, LoRaWAN network servers) and run them when available, for example at an OMA TestFest.
- **P2: peer gaps.**
  - Wakaama's LwM2M 1.0 example fails to compile at the pinned commit; 1.0 is covered by Anjay `-V 1.0` instead.
- **P2: Zephyr interop on the local colima VM is flaky under load** (CI is 66/66). Make local runs robust by giving the VM more CPU or pinning the DUT.

### Feature gaps and known limits (P1)

These limits apply to the current code.

**Security and transports**
- The Leshan API supports OSCORE-only security information when an OSCORE credential store is configured. Mixed TLS and OSCORE writes are rejected because there is no cross-store atomic write contract.
- TLS over TCP supports certificates only, because Go's crypto/tls has no TLS-PSK or raw public keys (`transport/coap/tcp.go:58`). PSK over TCP is not planned ([#952](https://github.com/fiumaralabs/lwm2m/issues/952)), so ETS 1.1-int-406 ([#689](https://github.com/fiumaralabs/lwm2m/issues/689)) stays open. PSK works over DTLS 1.2 and 1.3.
- PSK pattern checks reject obvious weak credentials but cannot establish entropy (`security/psk.go:5`).
- SMS Secured-mode counters default to memory; applications must explicitly configure a durable counter store to retain replay protection across restarts (`transport/sms/securedpacket.go:90`).

**Device management and data model**
- Leshan API Create reservations cover ID-less and explicit-ID requests through the same API instance, not other writers.
- CoAP downlink block size is configured server-wide rather than per endpoint (`server/server.go:49`, `transport/coap/coap.go:299`).
- `model` enforces recognized numeric enumerations and ranges, but leaves unrecognized RangeEnumeration text unenforced (`model/schema.go:83`, `model/schema.go:99`).
- `lwm2m.ParsePath` rejects ID 65535, so codecs carry workarounds (`path.go:41`, `codec/omajson/omajson.go:234`).
- OBS-04: the client restarting its notification timer cannot be seen from the server; it stays partly proven by design (`spec/standards-1.2.md:199`, `server/observe_test.go:26`).

**Bootstrap**
- In `lwm2md`, Bootstrap-Server PSKs are kept in memory and lost on restart, even with `-store`. Credentials set through `/v1/devices/{ep}/bootstrap/credentials` are stored but not used by the Bootstrap-Server (`cmd/lwm2md/main.go` passes no security store to `bootstrap.New`).
- Bootstrap-Finish 4.06 is reported by default. An optional corrective callback can use Bootstrap-Discover to supply deletes and writes, followed by a bounded Finish retry (`bootstrap.Config.CorrectFinish`).
- LwM2M 1.0-style server-initiated bootstrap is available through `bootstrap.Server.StartServerInitiated` with an application-supplied live peer. Client support and reachability are required.
- If Bootstrap-Discover is unsupported, ACL account checks against existing client accounts are skipped with a warning (`bootstrap/session.go:98`).
- Typed Bootstrap configuration is planned as whole-instance writes, including over HTTP; raw writes can target a resource (`bootstrap/config.go:175`, `bootstrap/config.go:526`). Tbl 7.1.2-1 shows per-resource writes.

**EST and Leshan API**
- EST's router supports explicitly configured ArbitraryLabel routes and opt-in `/.well-known/core` discovery (`security/est/est.go`).
- Leshan API:
  - The configured server certificate is exposed; server RPK is not exposed.
  - REQUEST_RESPONSE is emitted for completed delayed queue-mode requests when `leshanapi.Options.DelayedQueueMode` is enabled. SLEEPING and COAPLOG are not emitted.

### Production readiness (P1)

- **Persistence.** Add durable storage for remaining in-memory state (DTLS sessions are in v1.0). OSCORE credentials and sender sequence reservations can use SQLite in `lwm2md` (#424, #440); in-memory configurations remain non-durable.
- **Scale-out.** Routing by Connection ID across nodes, sharing DTLS session state, and node restarts without forcing every device to re-handshake (the original M10 milestone). Also leader-free expiry, and fan-out of observations and events.
- **Native northbound API.** Continue implementing and validating the contract in [doc/API.md](doc/API.md), including queued commands, events, webhooks, tenancy and authorisation. The native API exists; `leshanapi` remains available for compatibility.
- **Operations.** Extend metrics to cover remaining operational needs and improve tracing and release tooling. Native `/v1` requests carry request IDs and produce structured access logs. Server-observed inbound confirmable duplicates are counted by `lwm2m_coap_retransmissions_total` (#582).
- **Hardening.**
  - Continue expanding fuzzing of parsers and protocols beyond the existing targets and fuzz smoke runner (#553).
  - Run load and soak tests: 100k+ registrations, sleepy-fleet wake storms, NAT-rebind storms. The opt-in load harness also exercises SQLite registration persistence across a store reopen.
  - Get an external security review of the DTLS demux, OSCORE, SMS Secured mode and the bootstrap paths.
  - The nightly `-race` stress job guards against the one race seen once before.
- **Resource bounds.** OSCORE observation cleanup is bounded per registration ([#652](https://github.com/fiumaralabs/lwm2m/pull/652)). SMS OSCORE lookup uses the optional `server.SMSLookup` index; stores without it use bounded hints and fall back to a scan (`transport/sms/sms.go:434`, `transport/sms/sms.go:461`). Leshan SSE uses a bounded per-subscriber channel and drops events for stalled readers (`leshanapi/events.go:39`, `leshanapi/events.go:110`).

### Spec work (P2)

- Implementation gap-fills are recorded in `spec/standards-1.2.md` A-32–A-37.
- Track OMA LwM2M releases after 1.2.2 and new ETS versions, and re-run the requirement extraction for each.
- Report the TS and ETS errata found (malformed TLV examples, the MQTT Send opcode, the stale HTTP Bootstrap-Read table, about 25 ETS errors) to OMA.

### Housekeeping (P2)

- Keep `doc/ARCHITECTURE.md`, `README.md` and the package docs in step with each item above.
