# Design: lean UDP transport for plain CoAP

Status: proposal for [#976](https://github.com/fiumaralabs/lwm2m/issues/976). Nothing here is implemented.
Code references are to `e869722`, go-coap v3.5.4 and pion/dtls v4.0.4.

## Recommendation

1. Build a small CoAP/UDP message layer for **plain CoAP only** (`coap://`, including OSCORE over it) and keep DTLS on go-coap and pion.
2. Peers become table entries without goroutines. A few `SO_REUSEPORT` readers do the protocol work; a bounded worker pool runs the LwM2M core.
3. Ship it behind `-udp-transport lean`, off by default, until the whole test suite and both interop suites pass on it and the benchmark reaches 78k registrations/s.
4. Land #971, #973, #974 and #975 first. The prototype's 88-90k includes them; without the lean transport they reach 44k.
5. Check the benchmark right after the request path works (phase 2), before writing retransmission and block-wise. The margin over the target is thin (see [Performance budget](#5-performance-budget)).

What this does not do: it gives **DTLS fleets nothing**. Those benefit from #971 and #973-#975 only. DTLS load has not been measured yet, and that measurement should decide what happens after this work.

### How claims are marked

- **[probe]**: observed with a throwaway test against the current code while writing this note.
- **[code]**: from reading the code, not run.
- **[bench]**: from the profiling runs behind #976.
- **[estimate]**: a judgement, to be replaced by a measurement.

## 1. What the current path does

A datagram on `ListenUDP` goes through go-coap's single read loop, a per-peer `client.Conn`, that connection's queue and goroutine, `Binding.processUDP`, go-coap's dedup and block-wise layers, and `Binding.serveCoAP`, into `Server.HandleUplink` or `AcceptNotification`.

**Where the two goroutines per peer come from [probe]:** one is go-coap's `ReceivedMessageReader`. The other is ours: `Binding.peer` starts a goroutine that waits for the connection to close. Replacing it with `context.AfterFunc` gave 1.00 goroutine per peer instead of 2.00, and the `transport/coap` tests still passed. That one-line change is worth making now, and it helps DTLS too.

### 1.1 Behaviour to keep, and where it lives

| Behaviour | Today | Lean path |
|---|---|---|
| **Dedup and response cache** (RFC 7252 §4.5) | go-coap, per connection: message ID to encoded reply, 247 s (EXCHANGE_LIFETIME) | Must build |
| **No ACK when a notification could not be stored** | `abortNotification` panic skips go-coap's ACK and cache | Must build, as a return value |
| **CON retransmission** of reads, writes, executes, observes | go-coap | Must build |
| **One outstanding request per peer** (NSTART=1) | go-coap: `nStart` 1 and one parallel request per connection | Must build |
| **Token and message ID matching**, piggybacked and separate responses | go-coap | Must build |
| **Observe sequence numbers** (RFC 7641 §3.4) | Our core: `newerNotification` in `server/observe.go` | Nothing: pass the Observe value and token through |
| **Reset for an unknown observation** (OBS-02), CON and NON | Our binding: `processUDP` | Must port |
| **Block1 uploads from devices** | Our `block1.go`: key is peer, method, path, Request-Tag; 1 MiB cap | Reuse, after removing its go-coap types |
| **Block1 to devices** (firmware push, large writes) | go-coap, 512-byte blocks, plus our Request-Tag | Must build |
| **Block2 from devices** (large reads) | go-coap | Must build |
| **Block2 firmware download** | `fota.FileServer`, its own listener on 5693 | Not affected |
| **Queue mode**: send only when awake, one at a time (QM-02) | Our core: `server/queue.go` | Nothing: keep the peer reachable while registered |
| **Reply before follow-up actions** (GEN-10) | Binding runs `after` once the reply is written | Must keep the order |
| **Idle peers** dropped after 16 s unless registered | go-coap monitor plus `keepconn.go` | Must build |
| **Reply from the address the device used** | go-coap reads and sets the packet's local address | Must build (§2.3) |
| **OSCORE** | `OSCORE.intercept` on go-coap types; `HandleCoAP` for other bindings | Use `HandleCoAP`, with two fixes (§2.8) |
| **Shutdown** waits for handlers and `after` | `Binding.gate`, `processUDP` | Must keep |

The Bootstrap-Server (5783) and the firmware server (5693) create their own go-coap servers and stay as they are.

**NAT rebinding.** Without DTLS there is no Connection ID, so a new address is a new peer. The core already handles this: an Update from another address gets 4.04 and the device registers again (REG-17), and queued requests move to the new registration. The lean path must not try to be clever here. The old peer stays until its registration is replaced or expires.

### 1.2 Current behaviour not to copy

Porting go-coap exactly would port these too. Each needs a test, and each can be fixed on the current path separately.

| Finding | Evidence | Lean path |
|---|---|---|
| Retransmission runs on a 4 s tick with linear spacing: an unanswered Read was sent at 0.0 s and 4.0 s. RFC 7252 §4.2 wants 2-3 s, then doubling | [probe] | RFC timing |
| A Reset in reply to our request is ignored: the Read returned only when the request timeout ended (5 s in the test, 93 s by default) | [probe] | Fail at once |
| A CoAP ping gets an empty ACK. RFC 7252 §4.3 requires a Reset | [probe] | Reset |
| A retransmitted **final** Block1 block gets 4.08, because `block1.go` runs before the dedup cache. The original got 2.01 | [probe] | Dedup first |
| One malformed datagram closes the peer; the next Read failed with "connection was closed" | [probe] | Drop the datagram, keep the peer |
| A notification larger than one block is lost. go-coap logs "cannot request body without paired request"; with our test client the server then saw a 4.05 notification | [probe] | Fetch the rest (RFC 7959 §2.6) |
| A composite read whose path list exceeds one block fails with "unsupported command": go-coap has no block-wise FETCH | [probe] | Supported |
| When one peer's 16-message queue is full, the only read loop blocks, for every peer | [code] | Drop for that peer only |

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

- **Key:** remote address and port, plus the local address when the socket is bound to a wildcard. go-coap keys on both today. IPv4-mapped IPv6 addresses are normalised once, on read.
- **Shards:** 64 maps, each with its own mutex, chosen by a hash of the key. The prototype used the port number, which is uneven when ports are not random.
- **Lock order:** shard, then peer. Never call the core, a store or a socket with either held. The prototype calls `Registered` under the shard lock.
- **Peer contents:** address, cached identity, dedup entries, message ID counter, pending exchanges, inbound queue. Exchange state is allocated on the first downlink, so a device that only sends Updates stays small.
- **Identity:** `server.Peer` values are compared by the core, so a peer is one pointer for its lifetime.

DTLS would key on CID first and address second, as `dtlscoap/demux.go` does. The table should not assume that the key is an address, but v1 does not add a CID index.

### 2.3 Sockets and replies

- **Linux:** one `SO_REUSEPORT` socket per reader, `GOMAXPROCS` readers by default. The kernel hashes addresses and ports, so a device stays on one socket while the socket set is unchanged. Correctness must not depend on that.
- **Other systems:** one reader. `SO_REUSEPORT` does not balance UDP the same way on macOS.
- **Replies** go out on the socket the peer last arrived on. Every socket has the same local port, so a NAT sees the same flow whichever one sends.
- **Source address:** on a wildcard bind (the default, `:5683`) the kernel may choose another local IP for the reply. Devices with connected sockets drop that, and Leshan's client answers 5.00 to requests from an unknown address. So read the destination with `IP_PKTINFO`/`IPV6_PKTINFO` and set it on send. Skip this when bound to one address.
- **Second daemon on the same port:** today it fails to start. With `SO_REUSEPORT`, two processes of the same user would silently split the traffic. Do a plain test bind first and fail if it is taken.

[bench] 50k registrations, 2 cores, 2 runs each:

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
| Peers without a registration | 100,000 | Drop the longest idle one |
| Block1 bodies, total | 64 MiB | 4.13 or 5.03 |

Dropping a CON without an ACK is safe: the device retransmits with backoff. ACKs and responses never queue behind requests. Every drop increments a counter on `/metrics`.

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

- **Retransmission:** first timeout random in 2-3 s, doubling, at most 4 retransmissions. An empty ACK stops it; the caller's context then bounds the wait.
- **Matching:** ACK and Reset by message ID, and a piggybacked response must also carry our token. A separate response matches by token, and may arrive before its ACK. Unlike go-coap, only ACK and Reset match by message ID, so a device's own IDs cannot collide with ours.
- **Message IDs** start from a listener-wide counter, so a peer that is dropped and recreated does not reuse recent ones.
- **Delivery** to a waiting caller never blocks the reader: a one-slot channel, later copies dropped.
- **Errors:** a timeout must satisfy `errors.Is(err, context.DeadlineExceeded)`, because `operations/executor.go` uses that to report `timeout` rather than `failed`. A Reset returns its own error immediately.

**Timers:** one timing wheel per listener (100 ms ticks) holds retransmissions and block transfers. Only active exchanges are on it. Idle peers and old dedup entries are swept one shard per tick, so there is no pass over all peers at once. `time.AfterFunc` per exchange would also work; the wheel is preferred because tests can drive it with a fake clock.

go-coap checks every connection every 4 s, and the peer's own caches on every datagram. That was about 11% of the CPU at one Update per 60 s [bench].

### 2.8 Block-wise and OSCORE

**To devices (Block1):** 512-byte blocks by default, Request-Tag on each, a new message ID per block. Follow a smaller size in the device's 2.31 or 4.13. Must work for PUT, POST, FETCH and iPATCH.

**From devices (Block2):** request following blocks with the same options, check the ETag, cap the total size. For an Observe response or a notification, fetch the rest with a new token and without Observe, then deliver one complete message to the core.

**OSCORE** plugs in through the existing `CoAPWire` interface, with two changes:

- `HandleCoAP` ignores a failure to store a notification, so the device would get an ACK for lost data. It must return that error.
- `wirePeer` entries are never removed when a peer goes away. That is fine for SMS numbers, but leaks with UDP addresses.

## 3. DTLS

pion also works with goroutines per connection. **A registered DTLS peer costs 6 [probe]:** three in pion (handshake state machine, record reader, CID path reader), two in go-coap (connection loop, message reader), one in our binding.

| Option | Goroutines per peer | Cost and risk |
|---|---|---|
| **A. Keep it as is** | 6, or 5 with the `AfterFunc` change | None. No gain otherwise |
| **B. pion's `DetachedConn` under the lean peer table** | 2 [probe], plus none of ours | Medium: 800-1,200 lines [estimate]. We feed datagrams and collect output, and must port the CID routing and same-port takeover from `demux.go`. Each datagram still passes through pion's goroutines, so it cannot run on a reader. The probe covered PSK on DTLS 1.2 without CID |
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

About 80 test files create a CoAP binding or UDP listener themselves. Instead of editing them, a build tag changes the default: `go test -tags leanudp ./...`.

| Suite | How to run it on the lean path | What it covers |
|---|---|---|
| Unit and `testclient` | `-tags leanudp`, with `-race` | Everything that uses `ListenUDP` |
| Peers, 33 tests | Build argument for the tag in `interop/peers/Dockerfile` | **25 of 33** use plain CoAP: 7 Wakaama, 9 Anjay, 9 Anjay Lite |
| Zephyr, 66 tests | `LWM2MD_ARGS="-udp-transport lean" interop/zephyr/run.sh`; the CI job needs to pass the variable | **Only 2 of 66** (`test_nosec.py`) use plain CoAP; the rest use DTLS |

So **Zephyr 66/66 is needed but says little about this change.** Peers is the real interop gate. To get value from Zephyr, add a separate job that runs its device management and block-wise tests over NoSec, reported apart from the unmodified 66.

CI runs both transports from phase 2 until go-coap UDP is removed.

### 4.3 New tests

**Conformance table.** Raw datagrams in, expected datagrams out, on both paths, covering every row of §1.1 and §1.2. Known go-coap deviations are listed as expected failures, so a fix is noticed.

**Fault injection.** Extend `udpProxy` in `transport/coap/dtls_helpers_test.go`, which can already drop and modify datagrams, with seeded loss, duplication, reordering and delay in each direction.

| Test | Must hold |
|---|---|
| Register, Update, Send with 20% loss and 20% duplication | Each request takes effect once; the device gets the original reply |
| Duplicate while the handler is blocked | One effect, one reply |
| Lost ACK, then a separate response; response before ACK | Read succeeds, no second request |
| Notifications reordered and duplicated | Newest value wins; every CON is ACKed |
| Store fails on a notification | No ACK; the retry is processed |
| Block1 both ways and Block2 with each block lost once | Body identical; one effect |
| Silent device | Sends at RFC times (fake clock), then a timeout error |
| Rebinding during a Read and a block transfer | Old exchange fails; re-registration works; queued requests follow |
| One peer floods or has a stuck handler | Other peers' latency stays flat |
| Two local addresses, wildcard bind | Replies and requests come from the address the device used |
| Shutdown under load | Handlers finish; no goroutine left |

**Fuzzing.** Random datagram sequences against a listener: no panic, no stuck reader, bounded memory.

**Leaks.** The goroutine count is the same at 1,000 and 50,000 peers, and peers, dedup entries and OSCORE entries return to zero after de-registration and expiry.

## 5. Performance budget

[bench] CPU per registration at 50,000 clients, from process CPU time:

| | Local VM, 2 cores | Hetzner ccx33, 4 vCPU |
|---|---|---|
| v0.1.0 | 108-122 µs | 222 µs |
| Prototype, 4 readers | 21 µs | not run |

The Hetzner run spends 1.8-2.1 times the CPU of the VM per registration. Its 4 vCPU are 2 physical cores. Applying that ratio to the prototype gives 39-44 µs, so **81-91k registrations/s at the CPU use measured there** (355%). The target of 78k allows 45 µs, or **22-25 µs on the VM**.

That leaves 1-4 µs on the VM for what the prototype skips: the worker hand-off, source addresses, full dedup and metrics. It may not fit. Places to find more:

1. `registerExchange` and `registerFingerprint` build JSON to hash it: about 6% of the prototype's CPU.
2. Batched syscalls (§2.3).
3. A dedicated parser (§2.1).

The generator tops out at 118-139k/s, so it is not the limit at 78k.

**A note on #973.** In the registration profile, the map scan is `Server.replayRemember`, the Register replay cache, at 18% of the CPU. It does not appear in the profile at one Update per 60 s, so that fix should speed up registrations but not Updates.

## 6. Plan

Every phase is several PRs of reviewable size. A phase starts when the previous gate is met.

| Phase | Content | Gate |
|---|---|---|
| **0. Groundwork** | #971, #973, #974, #975; the `AfterFunc` change | 1 goroutine per plain peer. VM: at least 40k reg/s with go-coap (prototype: 44k) |
| **1. Tests first** | Conformance table and fault injection, on go-coap | Every row of §1.2 reproduced by a test |
| **2. Request path** | Sockets, peers, dedup, workers, shutdown, flag. Register, Update, De-register, single-datagram Send | VM: at most 22 µs CPU per registration. **Hetzner: at least 78k reg/s.** Same goroutine count at 1k and 50k peers |
| **3. Downlink** | Exchanges, timers, Observe, ping and Reset | Fault tests pass. Reads at 1,000/s: p99 at most 0.31 ms on Hetzner (now 0.286 ms) |
| **4. Block-wise and OSCORE** | §2.8 | `go test -race -tags leanudp ./...` clean; peers 33/33 and Zephyr 66/66 on **both** paths |
| **5. Default** | Full benchmark, 24 h soak with loss, docs; then change the default | The final gate below |
| **6. Clean-up** | Remove go-coap's UDP server from `transport/coap` one release later | No open regressions |
| **DTLS** | Measure PSK registrations, Updates and memory; then choose A or B | Separate design note |

**Stop rule:** if phase 2 misses 78k on Hetzner after the three items in §5, stop and review before phases 3 and 4. They are most of the risk and add no registration speed.

**Final gate**, same method as the benchmark behind #976: Hetzner ccx33, server pinned to vCPU 0-3 and generator to 4-7, fresh process per part, 3 repetitions, median with minimum and maximum.

| Measure | v0.1.0 | Gate |
|---|---|---|
| Registrations/s at 50,000 clients | 15,996 | **at least 78,000** |
| Failed requests | 0 | 0 |
| CPU, 10,000 clients, one Update per 6 s | 32.3% | at most 12% |
| CPU, 10,000 clients, one Update per 60 s | 4.58% | at most 2.5% |
| Memory, 10,000 clients, one Update per 60 s | 420 MB | at most 200 MB |
| Read p99 at 1,000/s | 0.286 ms | at most 0.31 ms |

The benchmark runs every server with default settings. Results measured with `-udp-transport lean` before it is the default must say so.

### Size [estimate]

| Part | Lines |
|---|---|
| Sockets, readers, source address | 350 |
| Peer table, dedup, expiry | 350 |
| Workers, limits, shutdown | 200 |
| Exchanges, timing wheel | 400 |
| Block-wise, including the `block1.go` refactor | 450 |
| Adapter, OSCORE, flag, metrics | 350 |
| **Product code** | **about 2,100** |
| **Tests** | **about 2,000** |

## 7. Risks

| Risk | Mitigation |
|---|---|
| The full path is slower than the prototype and misses 78k | Measured in phase 2, with a stop rule |
| We own a CoAP message layer, and its bugs | Conformance table, fault injection, fuzzing, three independent clients, go-coap as fallback |
| A blocked reader stalls thousands of devices | Readers never call the core and never do a blocking send; flood test |
| Pooled buffers leak data between devices | Copy at the core boundary; race tests; overwrite returned buffers in tests |
| RFC timing changes when devices see retransmissions | Closer to the RFC than today; noted in the changelog; peers suite |
| Loopback numbers do not hold on real networks | Soak with loss and delay; no claim beyond the benchmark setup |
| Spoofed source addresses fill the peer table | Cap on unregistered peers. Plain CoAP has no address validation, as today |
| Two transports to maintain | Limited to phases 2-6; go-coap stays for DTLS and TCP in any case |

## 8. Decisions needed

1. Plain CoAP only in v1, DTLS unchanged (§3)?
2. Fix the §1.2 deviations in the lean path rather than copy go-coap? Recommended: yes, and fix lost large notifications and the 4.08 on a repeated final block on the current path too, since DTLS devices go through the same code.
3. The stop rule after phase 2?
