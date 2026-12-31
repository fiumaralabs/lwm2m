# Design: lean UDP transport for plain CoAP

Status: approved for building ([#976](https://github.com/fiumaralabs/lwm2m/issues/976), decisions in [§8](#8-decisions)). The transport itself is not implemented yet.
Code references are to `640c091`, go-coap v3.10.0 and pion/dtls v4.0.4, unless a line says otherwise.

## Recommendation

1. Build a small CoAP/UDP message layer for **plain CoAP only** (`coap://`, including OSCORE over it) and keep DTLS on go-coap and pion.
2. Peers become table entries without goroutines. A few `SO_REUSEPORT` readers do the protocol work; a bounded worker pool runs the LwM2M core.
3. Ship it behind `-udp-transport lean`, off by default, until the whole test suite and both interop suites pass on it and it meets the [final gate](#final-gate): at least as many registrations/s as Leshan 1.5.0 on the same VM on the same day.
4. Check the benchmark right after the request path works (phase 2), before writing retransmission and block-wise. The margin over the target is thin (see [Performance budget](#5-performance-budget)).

What this does not do: it gives **DTLS fleets nothing**. DTLS load has not been measured yet, and that measurement should decide what happens after this work.

### How claims are marked

- **[probe]**: observed with a throwaway test. Probes on `e869722` (go-coap v3.5.4) are marked as such.
- **[code]**: from reading the code, not run.
- **[bench]**: from the profiling runs behind #976 (local VM) or the benchmark runs of 2026-12-30 and 2026-12-31 (Hetzner ccx33).
- **[estimate]**: a judgement, to be replaced by a measurement.

### What changed since the first version (2026-12-30)

| Change | Effect on this design |
|---|---|
| #977, #978, #979, #992 merged (issues #973, #971, #974, #975) | The groundwork of phase 0. Replay cache, event encoding and event fan-out no longer dominate the profile |
| #993: go-coap v3.10.0 | Fixes most of [§1.2](#12-deviations-found-and-their-status). Its new default limit of 4,096 connections per listener is switched off, because each registered device holds one |
| #994 | RFC retransmission timing, large notifications, and a cancelled request no longer closes a DTLS session. Unfinished DTLS/TLS handshakes are capped at 8,192 per listener |
| #996 | Notifications after a NAT rebind are delivered again. Plain UDP now runs through go-coap's DTLS server with our own listener, at **3 goroutines per peer** instead of 2 |
| Benchmark rerun of 2026-12-31 | 24,112 registrations/s, up from 13,758 for v0.1.0 on the same VM; Leshan 1.5.0 reached 64,788. The VM was slower than the first one, so the gates are now relative |

## 1. What the current path does

A datagram on `ListenUDP` goes through our read loop (`udplistener.go`), a per-peer go-coap `client.Conn`, that connection's queue and goroutine, `Binding.processUDP`, go-coap's dedup and block-wise layers, and `Binding.serveCoAP`, into `Server.HandleUplink` or `AcceptNotification`.

**Three goroutines per peer [probe: 3.02]:**

1. go-coap's connection goroutine, which since #996 only waits in `udpConn.Read` until the connection closes;
2. go-coap's `ReceivedMessageReader`;
3. ours: `Binding.peer` starts one that waits for the connection to close.

Replacing the third with `context.AfterFunc` still works: 2.02 per peer, and the `transport/coap` tests pass [probe]. It also saves one per DTLS peer. It has not been merged.

### 1.1 Behaviour to keep, and where it lives

| Behaviour | Today | Lean path |
|---|---|---|
| **Dedup and response cache** (RFC 7252 §4.5) | go-coap, per connection: message ID to encoded reply, 247 s (EXCHANGE_LIFETIME) | Must build |
| **No ACK when a notification could not be stored** | `abortNotification` panic skips go-coap's ACK and cache | Must build, as a return value |
| **CON retransmission** of reads, writes, executes, observes | go-coap, driven every 100 ms by `internal/coapdo` while a request is in flight | Must build |
| **One outstanding request per peer** (NSTART=1) | go-coap | Must build |
| **Token and message ID matching**, piggybacked and separate responses | go-coap | Must build |
| **Observe order** (RFC 7641 §3.4) | Our core: `NoteNotification` on arrival, `newerNotification` on delivery | Call both with the arrival time (`Message.Received`) |
| **Who may send from an unknown address** | Our listener: `udpListener.admit` | Must port (§2.2) |
| **Reset for an unknown observation** (OBS-02), CON and NON | `udpListener.admit` and `processUDP` | Must port |
| **Large notifications** (RFC 7959 §2.6) | Ours: `notification.go`, `transfers.go` | Port the rules (§2.8), without their goroutine |
| **Block1 uploads from devices** | Our `block1.go`: key is peer, method, path, Request-Tag; 1 MiB cap | Reuse, after removing its go-coap types |
| **Block1 to devices** (firmware push, large writes) | go-coap, 512-byte blocks, plus our Request-Tag | Must build |
| **Block2 from devices** (large reads) | go-coap | Must build |
| **Block2 firmware download** | `fota.FileServer`, its own listener on 5693 | Not affected |
| **Queue mode**: send only when awake, one at a time (QM-02) | Our core: `server/queue.go` | Nothing: keep the peer reachable while registered |
| **Reply before follow-up actions** (GEN-10) | Binding runs `after` once the reply is written | Must keep the order |
| **Idle peers** dropped after 16 s unless registered | go-coap monitor plus `keepconn.go` | Must build |
| **Reply from the address the device used**; multicast ignored | Our listener | Must port (§2.3) |
| **OSCORE** | `OSCORE.intercept` on go-coap types; `HandleCoAP` for other bindings | Use `HandleCoAP`, with two fixes (§2.8) |
| **Shutdown** waits for handlers and `after` | `Binding.gate`, `processUDP` | Must keep |

The Bootstrap-Server (5783) and the firmware server (5693) create their own go-coap servers and stay as they are.

**NAT rebinding.** Without DTLS there is no Connection ID, so a new address is a new peer. The lean path keeps what #996 settled:

- A notification from a new address is delivered if its token belongs to an active observation. The ACK, and the requests for further blocks, go to the new address.
- A notification **never moves the registration**. A NoSec Update from the new address gets 4.04 and the device registers again (REG-17); queued requests move to the new registration. With OSCORE the Update gets 2.04.
- The old peer stays until its registration is replaced or expires.

### 1.2 Deviations found, and their status

The first version of this note found these with probes on `e869722`. They were fixed on the current path too, not only planned for the lean one.

| Finding | Fixed by | Test, all in `transport/coap` |
|---|---|---|
| Retransmission ran on a 4 s tick with linear spacing | #994 | `TestRequestRetransmissionBacksOff` (COAP-01) |
| A Reset in reply to our request was ignored until the timeout | #993 | `TestResetFailsRequest` (COAP-02) |
| A CoAP ping got an ACK instead of a Reset | #993 | `TestPingGetsReset` (COAP-03) |
| A repeated **final** Block1 block got 4.08 instead of the original 2.01 | #993 | `TestRetransmittedFinalBlock1` (COAP-04) |
| A notification larger than one block was lost | #994 | `TestLargeNotificationFetchesRest` (COAP-05) and others, see §4.3 |
| One malformed datagram closed the peer | #993 | `TestMalformedDatagramKeepsPeer` (COAP-06) |
| One peer's full queue blocked the read loop for everyone | #993 | `TestFullPeerQueueDoesNotBlockOthers` |
| A composite read whose path list exceeds one block failed | #993: 200 paths in five blocks now work [probe] | **None yet**: phase 1 |

Still open on the current path, and not to be copied:

| Issue | Lean path |
|---|---|
| [#997](https://github.com/fiumaralabs/lwm2m/issues/997): no cap on peers without a registration. One request from a new address costs 3 goroutines and about 21 KB until it is idle | Cap them (§2.5) |
| [#998](https://github.com/fiumaralabs/lwm2m/issues/998): the token of a DTLS device's observation is accepted over plain UDP | Accept a token only on the security mode of its observation (§2.2) |
| [#1003](https://github.com/fiumaralabs/lwm2m/issues/1003): memory at 10,000 clients went from 413 to 594 MB and Read p99 from 0.952 to 1.10 ms since v0.1.0. #996 explains about half of the extra live memory; the rest is not bisected | Find the cause before phase 2 is measured: if it is in code both paths share, the lean path has it too |
| Each request in flight costs a goroutine and a 100 ms ticker: 64% of a core at 10,000 in flight | One timer for all (§2.7) |
| An OSCORE notification with an inner Block2 is delivered with its first block only | Same limit in v1 |

### 1.3 Why not the prototype, or `internal/coapwire`

The prototype shows the possible gain. It is not a base to build on [code]:

- It runs the core on the reader. One slow store call stalls every peer on that socket.
- Its reader calls `coapwire.Conn.Receive`, which does a blocking send into a two-slot channel. Repeated ACKs can block the reader for good.
- A reader exits on any read error, not only on close.
- It keeps 4 replies per peer and none above 48 bytes, and does not mark requests in progress.
- It does not set the reply's source address, and skips the duplicate-CON metric.

`coapwire` suits SMS and LoRaWAN, but has no block-wise, no NSTART, no jitter and no expiry on cached replies. It also imports `transport/coap`, so `transport/coap` cannot import it.

## 2. Architecture

```text
 device ──► socket 1 ─ reader 1 ─┐                       ┌─► worker ─► core ─► reply, then after()
 device ──► socket 2 ─ reader 2 ─┼─► peer table (shards) ┤      (bounded pool)
 device ──► socket N ─ reader N ─┘        │              └─► waiting Exchange() call
                                          │
             timer goroutine: retransmissions, block transfers, expiry
```

Goroutines: N readers, one timer, a bounded pool, and one per API call that is waiting for a device. None per peer.

### 2.1 Packages

- `internal/coapudp`: sockets, peers, dedup, exchanges, block-wise. It knows CoAP, not LwM2M or OSCORE.
- `transport/coap`: adapts it to `server.Peer`, `HandleUplink`, `AcceptNotification` and OSCORE, and picks the transport in `ListenUDP`.

Messages use go-coap's `message.Message` and its UDP coder, which the OSCORE layer already uses. The prototype has a hand-written parser; add one only if a profile shows the coder matters.

### 2.2 Peer table

- **Key:** remote address and port, plus the local address when the socket is bound to a wildcard, plus the interface for link-local addresses. `udpKey` does the same today. IPv4-mapped IPv6 addresses are normalised once, on read.
- **Shards:** 64 maps, each with its own mutex, chosen by a hash of the key. The prototype used the port number, which is uneven when ports are not random.
- **Lock order:** shard, then peer. Never call the core, a store or a socket with either held. The prototype calls `Registered` under the shard lock.
- **Peer contents:** address, cached identity, dedup entries, message ID counter, pending exchanges, inbound queue. Exchange state is allocated on the first downlink, so a device that only sends Updates stays small.
- **Identity:** `server.Peer` values are compared by the core, so a peer is one pointer for its lifetime.

**Who gets a peer.** The rules of #996, plus #998. Everything that does not create a peer is answered without keeping state, with a reply no larger than the datagram.

| First message from an unknown address | Result |
|---|---|
| Request, CON or NON | New peer |
| Notification, CON or NON, with the token of an active observation **set up over plain UDP** | New peer; delivered; a CON is acknowledged at the new address |
| Notification with any other token, including that of a DTLS observation | Reset |
| Ping, or a CON with a malformed token | Reset |
| ACK, Reset, anything else | Ignored |

A notification for an OSCORE observation must also pass OSCORE verification; the token alone is not enough. The security-mode check also applies to a known peer. `KnownObservation` takes only a token today, so this needs the core change of #998 first.

DTLS would key on CID first and address second, as `dtlscoap/demux.go` does. The table should not assume that the key is an address, but v1 does not add a CID index.

### 2.3 Sockets and replies

- **Linux:** one `SO_REUSEPORT` socket per reader, `GOMAXPROCS` readers by default. The kernel hashes addresses and ports, so a device stays on one socket while the socket set is unchanged. Correctness must not depend on that.
- **Other systems:** one reader. `SO_REUSEPORT` does not balance UDP the same way on macOS.
- **Replies** go out on the socket the peer last arrived on. Every socket has the same local port, so a NAT sees the same flow whichever one sends.
- **Source address:** on a wildcard bind (the default, `:5683`) the kernel may choose another local IP for the reply. Devices with connected sockets drop that, and Leshan's client answers 5.00 to requests from an unknown address. So read the destination with `IP_PKTINFO`/`IPV6_PKTINFO` and set it on send, as `udplistener.go` does through go-coap. Skip this when bound to one address.
- **Multicast and broadcast** destinations are ignored, as today.
- **Second daemon on the same port:** today it fails to start. With `SO_REUSEPORT`, two processes of the same user would silently split the traffic. Do a plain test bind first and fail if it is taken.

[bench] 50k registrations with the prototype, local VM, 2 cores, 2 runs each:

| Setup | reg/s |
|---|---|
| 4 readers, one shared socket | 56.8k / 63.2k |
| 2 readers, `SO_REUSEPORT` | 73.6k / 84.2k |
| 2 readers, `SO_REUSEPORT`, batches of 32 | 64.9k / 92.1k |
| 4 readers, `SO_REUSEPORT` | 88.4k / 89.6k |

**Batching (`recvmmsg`/`sendmmsg`): not in v1.** The two batch runs differ too much to show a gain. Syscalls are about a third of the prototype's CPU, so it is the first thing to try if the target is missed. `golang.org/x/net` is already an indirect dependency.

### 2.4 Who does the work

**Readers do everything that cannot block:** decode, find the peer, answer duplicates, pings and Resets, match ACKs and responses to waiting exchanges.

**Workers run the core:** requests and notifications. They can block on SQLite, PostgreSQL or the admission service (up to 5 s by default). On a reader that would also delay ACKs, and so cause retransmissions.

The alternative, core on the reader, is what the prototype measured. The hand-off cost is unknown, so phase 2 measures both. **Rule: if the pool meets the phase 2 gate, delete the inline mode.** If only inline meets it, allow inline solely when every store is in memory, and bring that back for review.

**Order per peer:** one message at a time, in arrival order, as now. Each peer has a queue of up to 16 messages and is owned by at most one worker.

### 2.5 Limits and overload

| Limit | Default [estimate] | When full |
|---|---|---|
| Messages queued per peer | 16 | Drop the datagram |
| Messages queued in total | 8,192 | Drop the datagram |
| Workers | 256 | Queue |
| Cached replies per peer | 32 | Drop the oldest finished one |
| Peers without a registration | 100,000 | Drop the longest idle one of them |
| Block1 bodies, total | 64 MiB | 4.13 or 5.03 |

Dropping a CON without an ACK is safe: the device retransmits with backoff. ACKs and responses never queue behind requests. Every drop increments a counter on `/metrics`.

**Peers without a registration** (#997): the cap never evicts a registered device, and registered devices do not count towards it. Use the setting and default that #997 chooses, so both paths have one. A device that notifies from a new address counts as unregistered until it registers there; if its peer is dropped, its next notification creates a new one.

**Buffers:** each reader has one 64 KiB read buffer. A message for a worker is copied into a pooled 2 KiB buffer, or a larger one if needed. The buffer returns to the pool after the reply is sent. Anything the core keeps must be copied; race tests plus overwriting returned buffers in test builds check this.

### 2.6 Dedup

An entry is the message ID, its expiry, and either "in progress" or the encoded reply.

1. New: mark in progress, hand to a worker.
2. Duplicate, in progress: drop it. The reply is on its way.
3. Duplicate, finished: send the stored reply.
4. The notification could not be stored: remove the entry and send nothing, so the retry is processed (`TestNotifyFailureDoesNotCacheACK`).

This runs **before** Block1 reassembly. Entries last 247 s for CON and 145 s for NON.

The cap of 32 can drop a live entry when a device sends more than 32 messages in 247 s. With NSTART=1 a device finishes one CON before starting the next, so a retransmission is almost always for the latest one. The remaining risk is a datagram the network delayed past 32 newer ones. Accepted requests are also covered by the core for Register (its replay cache, the last 1,024 exchanges) and, when a receipt store is configured, for Send and Notify.

### 2.7 Exchanges and timers

- **Retransmission** (RFC 7252 §4.2, as #994): first timeout random in 2-3 s, doubling, at most 4 retransmissions, so the last one is sent within 45 s and the request fails within 93 s. An empty ACK stops it; the caller's context then bounds the wait.
- **Matching:** ACK and Reset by message ID, and a piggybacked response must also carry our token. A separate response matches by token, and may arrive before its ACK. Only ACK and Reset match by message ID, so a device's own IDs cannot collide with ours.
- **Message IDs** start from a listener-wide counter, so a peer that is dropped and recreated does not reuse recent ones.
- **Delivery** to a waiting caller never blocks the reader: a one-slot channel, later copies dropped.
- **Cancelling** a request ends its wait and its retransmissions and frees the peer's request slot. It **never interrupts a write**: no deadline is set on the shared socket for one request, and the peer stays. (#994 fixed the DTLS version of this, where a cancelled Read closed the session.)
- **Errors:** a timeout must satisfy `errors.Is(err, context.DeadlineExceeded)`, because `operations/executor.go` uses that to report `timeout` rather than `failed`. A Reset returns its own error immediately.

**Timers:** one timing wheel per listener (100 ms ticks) holds retransmissions and block transfers. Only active exchanges are on it. Idle peers and old dedup entries are swept one shard per tick, so there is no pass over all peers at once. `time.AfterFunc` per exchange would also work; the wheel is preferred because tests can drive it with a fake clock.

### 2.8 Block-wise and OSCORE

**To devices (Block1):** 512-byte blocks by default, Request-Tag on each, a new message ID per block. Follow a smaller size in the device's 2.31 or 4.13. Must work for PUT, POST, FETCH and iPATCH.

**From devices (Block2):** request following blocks with the same options, check the ETag, cap the total size.

**Large notifications** follow the rules of #994:

- Acknowledge first, then fetch, because a device may not answer requests before it has its ACK. If fetching or storing then fails, the value is lost and logged.
- Check the order on arrival, before fetching. An older notification is acknowledged and ignored. The 128 s of RFC 7641 §3.4 count from arrival, not from delivery.
- At most one transfer per observation. A newer notification, large or small, ends the older transfer at once; so does the end of the observation. A peer's transfers run one after the other.
- Each block request is the observation's request without Observe and with a new token. Accept smaller blocks. A changed ETag, another offset, a larger block or a body above the limit ends the transfer.
- An unprotected notification for an OSCORE observation is dropped before anything is fetched.

A transfer is state on the timing wheel, not a goroutine. A worker delivers the complete message.

**OSCORE** plugs in through the existing `CoAPWire` interface, with two changes:

- `HandleCoAP` ignores a failure to store a notification, so the device would get an ACK for lost data. It must return that error.
- `wirePeer` entries are removed when a security context is replaced, but not when a peer goes away. That is fine for SMS numbers, but leaks with UDP addresses.

## 3. DTLS

pion also works with goroutines per connection. **A registered DTLS peer costs 6 [probe, `e869722`]:** three in pion (handshake state machine, record reader, CID path reader), two in go-coap (connection loop, message reader), one in our binding.

| Option | Goroutines per peer | Cost and risk |
|---|---|---|
| **A. Keep it as is** | 6, or 5 with the `AfterFunc` change | None. No gain otherwise |
| **B. pion's `DetachedConn` under the lean peer table** | 2 [probe, `e869722`], plus none of ours | Medium: 800-1,200 lines [estimate]. We feed datagrams and collect output, and must port the CID routing and same-port takeover from `demux.go`. Each datagram still passes through pion's goroutines, so it cannot run on a reader. The probe covered PSK on DTLS 1.2 without CID |
| **C. Change pion so established connections need no goroutines** | 0 | High: needs upstream agreement or a fork, and a forked DTLS stack was already decided against (`interop/upstream-pion.md`) |
| **D. pion for the handshake, our own record layer after it** | 0 | High: our own encryption, replay windows, CID, alerts and DTLS 1.3 key updates. Not justified without numbers |
| **E. A C library through cgo** | 0 | High: ends the static `CGO_ENABLED=0` build and replaces a tested stack |

**Decision for v1: A.** Reasons:

1. #976's target is a plain CoAP benchmark, and plain CoAP needs none of this.
2. No DTLS load has been measured, so we do not know whether goroutines, crypto or the single-reader demux is the limit.
3. Two risky changes at once would make failures hard to place.

If DTLS measurements justify it, B is next: the message layer from §2 sits on top of it unchanged.

## 4. Migration

### 4.1 Switch

- Library: `coap.WithUDPTransport(coap.UDPGoCoAP | coap.UDPLean)`.
- Daemon: `-udp-transport gocoap|lean`, also in the JSON config. Default `gocoap`.
- `ListenUDP` keeps its signature. Above it, both paths meet the core through `server.Peer`, `HandleUplink` and `AcceptNotification`, so nothing else changes. Below it, both implement a small internal interface: local address and shutdown.
- `WithInboundCONCallback` passes every CON to a daemon-side tracker behind one mutex, only to count duplicates. The lean path knows its duplicates, so add a duplicate-only callback and use that.

**Rollback** is a restart with the other value. Neither path stores transport state, and devices re-register as after any restart.

### 4.2 Running the same tests on both

More than 60 test files create a CoAP binding themselves. Instead of editing them, the build tag `leanudp` changes one constant, the default transport. Both implementations are compiled in every build. The daemon's flag takes its default from the same constant; otherwise it would pass `gocoap` explicitly and hide the tag.

- **Set the tag with `GOFLAGS=-tags=leanudp`, not `go test -tags`.** Many daemon tests build `lwm2md` with `go build`, and only the environment variable reaches that build.
- An explicit `-tags` replaces the one in `GOFLAGS`, so the peers build needs `-tags interop,leanudp`.
- One test asserts which transport `ListenUDP` uses under the tag, so a wrong setup cannot pass on go-coap unnoticed.
- Tests of go-coap internals get `//go:build !leanudp`: `TestUDPAdmission` constructs `udpListener` directly, and gets a lean counterpart.
- There are no expected failures: a conformance test must pass on both paths.

| CI job | Change | Runs |
|---|---|---|
| `ci.yml`: `test` | None. It is a required check, so keep its name; a matrix would rename it | go-coap, every PR |
| `ci.yml`: `test-lean`, new | `GOFLAGS=-tags=leanudp go test -race -count=1 <scope>`, no PostgreSQL service | Lean, every PR |
| `ci.yml`: `race-stress` | Add `./transport/coap ./internal/coapudp` with the tag | Lean, nightly |
| `peers-interop.yml` | Matrix over both transports. New build argument `TAGS` (`interop` or `interop,leanudp`) for the two build commands in `interop/peers/Dockerfile`; one log artifact name per transport | Both, every PR |
| `zephyr-interop.yml` | Matrix over both transports. Pass `-e LWM2MD_ARGS="-udp-transport lean"` to `docker run`, which `run.sh` already supports and the CI job does not; one artifact name per transport | Both, nightly |

The scope of `test-lean` grows with the plan:

| Phase | Scope |
|---|---|
| 2 | `./internal/coapudp`, and a `-run` list of the request-path tests in `./transport/coap` and `./server` |
| 3 | Those two packages whole, with a `-skip` list for block-wise and OSCORE |
| 4 and later | `./...`, no skip list. `test-lean` becomes a required check |

The lean entries of the two interop workflows start in phase 4 as well: before that, the clients need features the lean path does not have yet.

What the interop suites cover: **25 of the 33 peers tests** use plain CoAP (7 Wakaama, 9 Anjay, 9 Anjay Lite), but **only 2 of the 66 Zephyr tests** (`test_nosec.py`) do. So Zephyr 66/66 is needed but says little about this change; peers is the real interop gate. To get value from Zephyr, add a separate job that runs its device management and block-wise tests over NoSec, reported apart from the unmodified 66.

### 4.3 Conformance and fault tests

**What exists.** From #993, #994 and #996 unless marked "older". All but `TestUDPAdmission` use real sockets. Those marked U+D run over UDP and DTLS, and their UDP half runs on the lean path under the tag. The spec rows are COAP-01 to COAP-06 and note C4 in `spec/README.md`.

| Area | Tests | Reusable on the lean path |
|---|---|---|
| Message layer, COAP-01 to 04 and 06 (`rfc_conformance_test.go`) | The five in [§1.2](#12-deviations-found-and-their-status), U+D | Yes |
| At most 5 transmissions, COAP-01 (`internal/coapdo`) | `TestDoStopsAfterMaxRetransmit` | No: it tests `coapdo` on a go-coap client |
| Large notifications, COAP-05 (`large_notification_test.go`) | `TestLargeNotificationFetchesRest`, `TestOlderLargeNotificationIsIgnored`, `TestNewerNotificationEndsTransfer`, `TestLargeNotificationFreshness`, `…FreshnessCountsFromArrival`, `…ETagChange`, `…SmallerBlocks`, `TestEndOfObservationEndsTransfer`, U+D; `TestLargeNotificationsOfManyObservations`, `TestLargeNotificationCannotBypassOSCORE`, UDP | Yes |
| Flood and overload | `TestLargeNotificationFlood`, `TestFullPeerQueueDoesNotBlockOthers`, UDP | Yes |
| NAT rebind and unknown addresses, C4 (`udp_rebind_test.go`) | `TestNotificationAfterRebind`, `TestOSCORENotificationAfterRebind`, `TestUnknownAddressCannotNotify`, `TestReplySourceAddress` (Linux for 127.0.0.2), `TestLargeUDPDatagram` | Yes |
| The admission table | `TestUDPAdmission` | Its table, not its code |
| More than 4,096 devices | `TestMoreClientsThanDefaultConnectionLimit` | Yes, but skipped with `-race`, so CI does not run it |
| Cancelled requests | `TestCancelledRequestKeepsConnection` (DTLS, TCP, TLS), `TestSupersededTransferKeepsDTLSSession` | No plain UDP case |
| Failed store: no ACK (older) | `TestNotifyFailureDoesNotCacheACK` | Yes |
| Block-wise without loss (older) | `TestBlockwise`, `TestRequestTagOnBlockwise`, `TestBlock1Uses512ByteBlocks`, `TestBlock1NewTokenPerBlock`, `TestBlock1BodyCaps`, `TestBlock2ConfiguredSize` | Yes |
| Separate responses, QM-07 (older) | `TestSeparateResponses` in `server` | Yes |

**What is missing.** Phase 1 writes these against the current path.

| Missing test | Must hold |
|---|---|
| **Message layer** | |
| Repeated single-datagram Register, Update and Send, CON and NON | One effect; a CON gets the original reply. Today only Block1 and notifications are repeated on a socket |
| Duplicate while the handler is blocked | One effect, one reply |
| Response before its ACK; ACK lost, then a separate response; separate response sent twice | Read succeeds, no second request, every CON is acknowledged |
| Silent device, through the binding | 5 transmissions at RFC times, then an error that is `context.DeadlineExceeded` |
| Two Reads at once to a device without queue mode | One request in flight (NSTART=1). Today only queue mode is tested |
| Cancelled Reads over plain UDP | The next Read goes out at once; the peer stays |
| **Block-wise** | |
| Composite read with a path list of several blocks | Works, UDP and DTLS |
| Block1 to a device that asks for smaller blocks | Continues in that size |
| Read with Block2 whose ETag changes | Fails; no mixed body |
| **Peers and addresses** | |
| Idle unregistered peer on plain UDP; registered one kept | The first is dropped, the second stays reachable. Only DTLS is tested |
| A device sends again from the same port after its peer was dropped | It gets a reply. The #996 review found this untested |
| Multicast destination; one device on two server addresses; malformed CON on an open peer; full queue | Ignored; two peers; Reset; peer kept. All four are untested according to the same review |
| Cap on unregistered peers under an address spray (with #997) | Bounded memory and goroutines; registered devices still reachable |
| Token of a DTLS observation over plain UDP (with #998) | Reset, not delivered |
| Shutdown under load on plain UDP | Handlers finish, no goroutine left. Only DTLS is tested |

**Fault injection.** `udpProxy` in `transport/coap/dtls_helpers_test.go` can drop, change and rebind. Add duplication, delay and reordering, with a seed that is printed on failure. None of these tests exist yet:

| Test | Must hold |
|---|---|
| Register, Update, Send with 20% loss and 20% duplication | Each request takes effect once; the device gets the original reply |
| Small notifications reordered and duplicated | Newest value wins; every CON is acknowledged |
| Block1 both ways and Block2, each block lost once | Body identical; one effect |
| Rebinding during a Read and during a block transfer | Old exchange fails; re-registration works; queued requests follow |
| One peer floods or has a stuck handler | Other peers' latency stays flat |

**Only for the lean path**, written with it in phase 2:

- **Fuzzing:** random datagram sequences against a listener. No panic, no stuck reader, bounded memory.
- **Leaks:** the goroutine count is the same at 1,000 and 50,000 peers. Peers, dedup entries and OSCORE entries return to zero after de-registration and expiry.
- **Timers:** the RFC times with a fake clock.

New rows in `spec/README.md` for RFC 7252 §4.5 (single datagrams), §4.7 (NSTART) and §5.2.2 (separate responses) come with their tests, so that `TestSpecCoverage` tracks them.

## 5. Performance budget

[bench] CPU per registration at 50,000 clients, from process CPU time:

| | Local VM, 2 cores | ccx33, 2026-12-30 | ccx33, 2026-12-31 |
|---|---|---|---|
| v0.1.0 (`cf090a2`) | 108-122 µs | 222 µs | 265 µs |
| Current path (`640c091`) | not run | not run | 162 µs |
| Prototype, 4 readers | 21 µs | not run | not run |
| Leshan 1.5.0 | not run | 47 µs | 54 µs |
| Leshan 1.5.0, registrations/s | not run | 77,768 | 64,788 |

The two ccx33 are the same type with the same binaries, but the second was slower for every server.

**The target in CPU.** The current path used 389% CPU for 24,112 registrations/s. Reaching 64,788 at the same CPU use allows **60 µs per registration, 37% of the current path**. The phase 2 gate on the local VM is therefore one third, which leaves some room.

**Can the design do that?** Scaling the prototype by its ratio to v0.1.0 gives 46-52 µs on the second ccx33, or 70-85k registrations/s [estimate]. On the first one the same calculation gave 81-91k against a target of 78k. That is a margin of roughly 5-30%, and the prototype skips the worker hand-off, source addresses, full dedup and metrics. It may not fit.

**Where the current path spends it [bench]**, profile of the 50,000-client step on 2026-12-31. Groups overlap, so they do not add up. With the profiler on, a registration cost 176-181 µs, 371 allocations and 3 new goroutines.

| Group | Share of CPU |
|---|---|
| go-coap's receive loop per connection, including our handler | 63% |
| Memory allocation (`mallocgc`) | 32% |
| Garbage collection | 29% |
| Our registration code (`HandleUplink`) | 17% |
| Growing goroutine stacks | 12% |
| System calls | 8% |
| Events after the reply (`runAfters`) | 5% |
| Replay cache | 1%, was 18% in v0.1.0 |

So what is left is mostly the per-connection model and the garbage it creates, which is what this design removes. Our own code and the events are about 22%, or 36 of the 60 µs [estimate]. That leaves about 24 µs for sockets (13 µs now), dedup, the hand-off and the remaining garbage collection.

Places to find more:

1. `registerExchange` and `registerFingerprint` build JSON to hash it: about 6% of the prototype's CPU.
2. Batched syscalls (§2.3).
3. A dedicated parser (§2.1).

## 6. Plan

Every phase is several PRs of reviewable size. A phase starts when the previous gate is met. "Same VM" means the same machine on the same day, see [Benchmark rules](#benchmark-rules).

| Phase | Content | Gate |
|---|---|---|
| **0. Groundwork** | Merged: #977, #978, #979, #992. Open: the `AfterFunc` change | **Closed with its gate not met**, see below |
| **1. Tests first** | The missing tests of §4.3 on the current path; #997 and #998 with their tests; the cause of #1003 | Every missing test and fault test exists and passes on go-coap |
| **2. Request path** | Sockets, peers, dedup, workers, shutdown, flag, `test-lean`. Register, Update, De-register, single-datagram Send | Local VM: CPU per registration at most 1/3 of the go-coap path. **ccx33: registrations/s at 50,000 clients at least Leshan 1.5.0's median.** Same goroutine count at 1k and 50k peers |
| **3. Downlink** | Exchanges, timers, Observe, ping and Reset | Fault tests pass. Read p99 as in the final gate |
| **4. Block-wise and OSCORE** | §2.8 | `test-lean` on `./...` clean; peers 33/33 and Zephyr 66/66 on **both** paths |
| **5. Default** | Full benchmark, 24 h soak with loss, docs; then change the default | The final gate below |
| **6. Clean-up** | Remove `udplistener.go` and the plain-UDP use of go-coap from `transport/coap` one release later | No open regressions |
| **DTLS** | Measure PSK registrations, Updates and memory; then choose A or B | Separate design note |

**Phase 0's gate** was 1 goroutine per plain peer and 40k registrations/s on the local VM with go-coap.

- **Goroutines: not met.** It is 3, because #996 added one to repair lost notifications. The `AfterFunc` change makes it 2. Reaching 1 would mean more work on the path this design replaces, so the lean path has to do it.
- **40k on the local VM: not measured** after the merges. On the ccx33 the current path reached 24,112.

**Stop rule:** if phase 2 misses its ccx33 gate after the three items in §5, stop and review before phases 3 and 4. They are most of the risk and add no registration speed.

### Benchmark rules

Absolute numbers do not carry over between VMs: Leshan 1.5.0 reached 77,768 registrations/s on 2026-12-30 and 64,788 a day later on the same VM type. So every gate compares servers on one VM on one day. **78k stays the reference number of the first run, not a gate.**

- **Setup:** Hetzner ccx33, server pinned to vCPU 0-3 and generator to 4-7, fresh process per part, at least 3 repetitions, server order rotated, median with minimum and maximum.
- **Servers in every run:** lean path and go-coap path from the same commit, v0.1.0 (`cf090a2`, the commit both benchmark runs used; its server code is identical to the tag's) and Leshan 1.5.0. v0.1.0 is there so that a regression in the current path (#1003) does not loosen a gate. Phase 2 needs only the registration part.
- **Close results:** if the ranges of the lean path and its limit overlap, add 2 repetitions of both. The median of 5 decides.
- **Generator check:** measure the generator against a do-nothing responder before and after the servers. The lower of the two medians must be **at least 1.3 times** Leshan's median registrations/s.

The generator check can fail:

| | 2026-12-30 | 2026-12-31 |
|---|---|---|
| Generator ceiling at 50,000 clients, range | 123-139k | 57-74k |
| Lowest median | 131k | 66k |
| Needed: 1.3 × Leshan 1.5.0 | 101k | 84k |
| Valid | Yes | **No** |

So the 64,788 of the second run may be too low, and it could not have been used to pass phase 2.

**If the check fails**, the registration result is invalid. It neither passes the gate nor triggers the stop rule, and the next phase waits. The CPU, memory and Read results stay usable, because their load is fixed and far below the ceiling. Then, in this order, always repeating **all** servers and the generator check:

1. Rent another ccx33.
2. Raise the number of requests in flight (200 now). On 2026-12-31 the generator used only 2.0-2.4 of its 4 vCPU at its ceiling, so more cores alone may not help.
3. Use a larger VM: the server stays on 4 vCPU, the generator gets the rest.

Steps 2 and 3 change the method, so their results are only compared within that run.

### Final gate

Both limits must hold. The ratios to Leshan for CPU and memory are those of the earlier absolute gates to Leshan's first run, so the gates are not looser than before. The last column applies them to the numbers of 2026-12-31, as an example.

| Measure | Against Leshan 1.5.0 | Against our own paths | 2026-12-31: Leshan / go-coap path / v0.1.0 | Limit there |
|---|---|---|---|---|
| Registrations/s at 50,000 clients | **at least 1.0×** | | 64,788 / 24,112 / 13,758 | 64,788 (run invalid, see above) |
| Failed requests | | 0 | 0 / 0 / 0 | 0 |
| CPU, 10,000 clients, one Update per 6 s | at most 1.3× | at most 0.6× go-coap path | 28.5% / 66.4% / 89.1% | 37% |
| CPU, 10,000 clients, one Update per 60 s | at most 1.1× | at most 0.6× go-coap path | 5.65% / 11.3% / 12.4% | 6.2% |
| Memory, 10,000 clients, one Update per 60 s | at most 0.3× | at most 0.5× go-coap path | 726 / 594 / 413 MB | 218 MB |
| Read p99 at 1,000/s | at most 1.0× | at most 1.1× the lower of go-coap path and v0.1.0 | 2.45 / 1.10 / 0.952 ms | 1.05 ms |

Also: 10,000 clients with one Update per 2 s for 10 minutes. Memory must be flat after 5 minutes; the current path levels off after about 4.

The benchmark runs every server with default settings. Results measured with `-udp-transport lean` before it is the default must say so.

### Size [estimate]

| Part | Lines |
|---|---|
| Sockets, readers, source address | 350 |
| Peer table, admission, dedup, expiry | 400 |
| Workers, limits, shutdown | 200 |
| Exchanges, timing wheel | 400 |
| Block-wise and large notifications, including the `block1.go` refactor | 500 |
| Adapter, OSCORE, flag, metrics | 350 |
| **Product code** | **about 2,200** |
| **Tests**, on top of those that exist | **about 1,500** |

## 7. Risks

| Risk | Mitigation |
|---|---|
| The full path is slower than the prototype and misses the target | Measured in phase 2, with a stop rule |
| The generator, not the server, is the limit | Generator check in every run; an invalid run decides nothing |
| We own a CoAP message layer, and its bugs | Conformance and fault tests on both paths, fuzzing, three independent clients, go-coap as fallback |
| A fix lands on one path only | Same tests on both paths on every PR, in full from phase 4 |
| A blocked reader stalls thousands of devices | Readers never call the core and never do a blocking send; flood test |
| Pooled buffers leak data between devices | Copy at the core boundary; race tests; overwrite returned buffers in tests |
| Loopback numbers do not hold on real networks | Soak with loss and delay; no claim beyond the benchmark setup |
| Spoofed source addresses fill the peer table | Cap on unregistered peers (#997). Plain CoAP has no address validation, as today |
| Someone who can read NoSec traffic copies a token and forges a notification | Unchanged from today: they can also forge the source address. OSCORE or DTLS prevents it |
| Two transports to maintain | Limited to phases 2-6; go-coap stays for DTLS and TCP in any case |

## 8. Decisions

The owner approved building #976 and decided on 2026-12-30 ([comment](https://github.com/fiumaralabs/lwm2m/pull/980#issuecomment-8236121334)):

1. **v1 is plain CoAP only.** DTLS stays on go-coap and pion (§3, option A).
2. **Fix the deviations of §1.2 on the current path too**, instead of copying them. **Done** ([#982](https://github.com/fiumaralabs/lwm2m/issues/982)):
   - **#993** (go-coap v3.10.0 and our changes around it): a Reset ends our request at once, a ping gets a Reset, a repeated final Block1 block gets the original response, a malformed datagram no longer closes the peer, a full queue no longer blocks other peers.
   - **#994**: retransmission timing, and notifications larger than one block.
3. **Stop rule kept:** if phase 2 misses the target after the three items in §5, stop and review before phases 3 and 4.

Changed since: the target of the stop rule and of the final gate was 78,000 registrations/s. It is now Leshan 1.5.0's median on the same VM on the same day, because the second VM was slower for every server.
