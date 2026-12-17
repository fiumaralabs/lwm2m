# Roadmap

Where the project stands and what is left to make it a feature-complete, production-grade LwM2M Server and Bootstrap-Server.

## Where we are

- **Spec coverage:** 273 requirement rows from OMA LwM2M 1.0.2, 1.1.1 and 1.2.2 (Core and Transport) in `spec/`. 265 are proven by tests (`// Proves:`, enforced by `TestSpecCoverage`), 4 are informative (no implementable behaviour, reason in `spec/coverage-informative.txt`), and 4 are pending on upstream pion/dtls (`spec/coverage-pending.txt`). Every proving test was audited with mutation checks.
- **Interop:**
  - The Zephyr LwM2M interop suite passes 66/66, unchanged, against `lwm2md`.
  - Anjay 3.15, Anjay Lite and Wakaama pass in CI (`interop/peers`).
- **Transports:** CoAP over UDP, DTLS 1.2/1.3 (PSK, X.509, CID), TCP/TLS (incl. TLS 1.3) and WebSockets; MQTT, HTTP, SMS (incl. Secured mode), NIDD and LoRaWAN.
- **Security:** OSCORE (with Echo and Appendix B.2), EST, COSE.
- **Other:** gateway objects, access control, FOTA, a Leshan-compatible REST API.
- **Dependencies:** upstream `pion/dtls/v4` (release candidate), no forks.

Priorities: **P0** blocks feature-completeness or correctness; **P1** needed for production use; **P2** depth, polish, wider interop.

---

## 1. Upstream: close the four pending requirements (P0)

| Item | Unblocks | Status | Next step |
|---|---|---|---|
| RFC 7250 raw public keys in pion/dtls | SEC-03, SEC-09, BS-10 (RPK mode) | Draft for review: fiumaralabs/dtls#1 (branch `rfc7250-raw-public-keys`) | Review, rebase on pion main, discuss API shape with maintainers, submit. Then re-enable RPK (`server.ErrRPKUnsupported` goes away), restore the RPK tests and OpenSSL RPK interop |
| `unknown_psk_identity` (115) alert | SEC-12 | Draft for review: fiumaralabs/dtls#2 (branch `unknown-psk-identity-alert`) | Same; then `TestDTLSAlerts` asserts 115 |
| DTLS 1.3 external PSK and PSK with PFS | PSK clients over DTLS 1.3; TLS13-05 features beyond certificates | Merged on pion main after v4.0.0-rc.3 | Move to the next pion v4 release; extend `SupportedTLS13Features` and add tests |
| pion/dtls v4 final release | Stable dependency (we are on an rc) | Upstream | Move when tagged |
| go-coap on pion/dtls v4 | Drop the indirect pion/dtls v3 dependency and parts of `internal/dtlscoap` | go-coap v3 depends on pion v3 | Propose a go-coap PR (or follow theirs) |
| Optional: our other two pion patches | Upstream value only; we re-implemented both in our code | Branches `resume-keeps-psk-identity`, `new-handshake-same-address` in the fork | Offer upstream after #1/#2; #253 (similar to the port-reuse fix) was declined before |

Pion's contribution policy applies: the submitter reviews and explains the code and writes PR descriptions in their own words. Reviewer notes are in `interop/upstream-pion.md`.

## 2. Validation on real devices and wider interop (P0/P1)

- **P0: real devices on cellular.** Follow `interop/REAL-DEVICE.md` (nRF9160/nRF9151 with modem-offloaded DTLS, and a Zephyr+mbedTLS board). It checks CID, surviving a NAT rebind without a new handshake, session resumption, queue-mode wake and firmware pull over Block2. Check the NCS Kconfig names against the SDK version you use, then turn the results into a recurring test.
- **P1: full OMA ETS automation.** `spec/ets-1.2.md` lists 155 ETS INT 1.2 cases; the Zephyr suite automates 60. Script the rest with `testclient` as the peer, starting with the 1.2-only cases (Profile ID int-110/111, Bootstrap-Pack int-11/12, attributes in Observe int-312/313, Discover depth int-264/266) and the multi-server cases. Needs ETS fixtures: a test CA, DNS names and a second server instance.
- **P1: interop for transports with no open-source peer.** OSCORE, EST, DTLS 1.3, MQTT, HTTP, SMS, NIDD, LoRaWAN and the gateway objects are proven only against our own `testclient`. Track commercial or new clients (Anjay commercial OSCORE/EST, modem LwM2M clients, LoRaWAN network servers) and run them when available, for example at an OMA TestFest.
- **P2: peer gaps.**
  - Anjay Lite X.509, CID and Execute are not run yet.
  - Wakaama's LwM2M 1.0 example fails to compile at the pinned commit; 1.0 is covered by Anjay `-V 1.0` instead.
- **P2: Zephyr interop on the local colima VM is flaky under load** (CI is 66/66). Make local runs robust by giving the VM more CPU or pinning the DUT.

## 3. Feature gaps and known limits (P1)

**Security and transports**
- OSCORE-only security information cannot be provisioned through the Leshan API: `server.SecurityInfo` does not carry OSCORE credentials, and `leshanapi` rejects security JSON without TLS information (`leshanapi/json.go:537`).
- TLS over TCP supports certificates only, because Go's crypto/tls has no TLS-PSK or raw public keys (`transport/coap/tcp.go:58`).
- PSK pattern checks reject obvious weak credentials but cannot establish entropy (`security/psk.go:5`).
- SMS Secured-mode counters default to memory; applications must explicitly configure a durable counter store to retain replay protection across restarts (`transport/sms/securedpacket.go:90`).

**Device management and data model**
- Leshan API ID-less Create reservations cover only concurrent requests through the same API instance, not explicit IDs or other writers.
- CoAP downlink block size is configured server-wide rather than per endpoint (`server/server.go:49`, `transport/coap/coap.go:299`).
- `model` leaves numeric enumerations, multi-part ranges and prose as free text (`model/schema.go:83`).
- `lwm2m.ParsePath` rejects ID 65535, so codecs carry workarounds (`path.go:41`, `codec/omajson/omajson.go:234`).
- OBS-04: the client restarting its notification timer cannot be seen from the server; it stays partly proven by design (`spec/standards-1.2.md:199`, `server/observe_test.go:26`).

**Bootstrap**
- When a client rejects Bootstrap-Finish with 4.06, the server reports it but does not correct the config and retry (`bootstrap/session.go:146`).
- LwM2M 1.0-style server-initiated bootstrap (Bootstrap-Server writes without a `/bs` request) is not implemented (`bootstrap/server.go:311`).
- If Bootstrap-Discover is unsupported, ACL account checks against existing client accounts are skipped with a warning (`bootstrap/session.go:98`).
- Typed Bootstrap configuration is planned as whole-instance writes, including over HTTP; raw writes can target a resource (`bootstrap/config.go:175`, `bootstrap/config.go:526`). Tbl 7.1.2-1 shows per-resource writes.

**EST and Leshan API**
- EST's router supports explicitly configured ArbitraryLabel routes and opt-in `/.well-known/core` discovery (`security/est/est.go`).
- Leshan API:
  - Registration `objectLinks` are rebuilt from the parsed list instead of echoed (`leshanapi/json.go:467`).
  - No server RPK or certificate is exposed (`leshanapi/leshanapi.go:697`).
  - The SLEEPING, COAPLOG and REQUEST_RESPONSE events are not emitted (`leshanapi/events.go:48`).

## 4. Production readiness (P1)

- **Persistence.** Add durable storage for remaining in-memory state, including DTLS sessions. OSCORE credentials and sender sequence reservations can use SQLite in `lwm2md` (#424, #440); in-memory configurations remain non-durable. DTLS resumption remains off by default; the PSK-enabled listener disables it, while certificate-only configuration can opt in (#474, #523).
- **Scale-out.** Routing by Connection ID across nodes, sharing DTLS session state, and node restarts without forcing every device to re-handshake (the original M10 milestone). Also leader-free expiry, and fan-out of observations and events.
- **Native northbound API.** Continue implementing and validating the contract in [doc/API.md](doc/API.md), including queued commands, events, webhooks, tenancy and authorisation. The native API exists; `leshanapi` remains available for compatibility.
- **Operations.** Extend metrics to cover remaining operational needs and improve structured logs, tracing and release tooling (tagged releases, changelog, semver; we are pre-v0.1). Server-observed inbound confirmable duplicates are counted by `lwm2m_coap_retransmissions_total` (#582).
- **Hardening.**
  - Expand fuzzing of parsers and protocols beyond the existing codec targets and fuzz smoke runner (#553).
  - Run load and soak tests: 100k+ registrations, sleepy-fleet wake storms, NAT-rebind storms.
  - Get an external security review of the DTLS demux, OSCORE, SMS Secured mode and the bootstrap paths.
  - The nightly `-race` stress job guards against the one race seen once before.
- **Resource bounds.** OSCORE observation cleanup is bounded per registration ([#652](https://github.com/fiumaralabs/lwm2m/pull/652)). SMS lookup has bounded hints (#475) but still falls back to a scan (`transport/sms/sms.go:446`). Leshan SSE uses a bounded per-subscriber channel and drops events for stalled readers (`leshanapi/events.go:39`, `leshanapi/events.go:110`).

## 5. Spec work (P2)

- Record, as A-entries in `spec/standards-1.2.md`, the gaps implementations had to fill:
  - COSE plaintext and AAD in MQTT Outer_Wrapper;
  - `/23` keys typed String;
  - `pct` used for MQTT Bootstrap-Read and Pack;
  - the `/0/x/7` length for SMS keys;
  - the Execute argument for the binding override;
  - DTLS 1.3 feature bits.
- Track OMA LwM2M releases after 1.2.2 and new ETS versions, and re-run the requirement extraction for each.
- Report the TS and ETS errata found (malformed TLV examples, the MQTT Send opcode, the stale HTTP Bootstrap-Read table, about 25 ETS errors) to OMA.

## 6. Housekeeping (P2)

- Merge the AEAD algorithm tables of `security/cose` and `security/oscore` (`security/cose/cose.go:41`).
- `testclient`: the TCP client's notify path, and the firmware worker's lifetime (`testclient/tcpclient.go:26`, `testclient/firmware.go:93`).
- Keep `doc/ARCHITECTURE.md`, `README.md` and the package docs in step with each item above.
