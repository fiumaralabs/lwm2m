# Design: lean UDP transport for plain CoAP

Status: approved for building ([#976](https://github.com/fiumaralabs/lwm2m/issues/976), decisions in [§8](#8-decisions)). The transport itself is not implemented yet. Phase 1, the tests, is merged; phase 2 starts from this text.
Code references are to `546bb8d`, go-coap v3.10.0 and pion/dtls v4.0.4, unless a line says otherwise. What is said about #1006 to #1034 refers to `b14717e`. The benchmarks ran on `640c091`, one commit earlier.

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
| #993: go-coap v3.10.0 | Fixes most of [§1.2](#12-deviations-found-and-their-status). Its new default limit of 4,096 connections per listener is switched off, because each registered device holds one. Its connection objects are larger: 5.6 KB more live heap per device |
| #994 | RFC retransmission timing, large notifications, and a cancelled request no longer closes a DTLS session. Unfinished DTLS/TLS handshakes are capped at 8,192 per listener |
| #996 | Notifications after a NAT rebind are delivered again. Plain UDP now runs through go-coap's DTLS server with our own listener, which costs one more goroutine per peer |
| #1004 | Removes our own goroutine per connection. Plain UDP is at **2 goroutines per peer**, down from 3 after #996 |
| Benchmark rerun of 2026-12-31 | 24,112 registrations/s, up from 13,758 for v0.1.0 on the same VM; Leshan 1.5.0 reached 64,788. The VM was slower than the first one, so the gates are now relative |
| [Design review](https://github.com/fiumaralabs/lwm2m/pull/980#issuecomment-8263278140) of 2026-12-31 | Duplicate detection (§2.6), overload (§2.5), shutdown (§2.9), OSCORE endpoints before phase 4 (§2.8), and the gates (§6) |
| [Second review](https://github.com/fiumaralabs/lwm2m/pull/980#issuecomment-8264082976), notes in #1007 | Order of `NoteNotification` and full dedup memory (§2.6), peers that cannot be dropped and restarts (§2.5), what phases 2 and 3 refuse (§2.8) |
| #1006, #1009, #1021 (issues #1005, #998, #997) | The current path has the rules this design asked for: OSCORE devices count as registered, a token is valid only with the security of its observation, and peers without a registration are capped |
| #1018 (issue #1010) | One registration lock per endpoint, and at most 64 Registers at once in the admission service or the store. The worker shares follow that limit (§2.5) |
| #1029 | At most 20 PostgreSQL connections, so that many store calls run at once, whatever the number of workers (§2.5) |
| #1013 to #1017, #1034 | The phase 1 tests. They found #1008, #1010, #1011 and #1012. §4.3 lists which of them gate phase 2 |
| [Review of #1035](https://github.com/fiumaralabs/lwm2m/pull/1035#issuecomment-8283557995) | At most one worker per endpoint name, so that Registers for one name cannot stop the others (§2.5) |

## 1. What the current path does

A datagram on `ListenUDP` goes through our read loop (`udplistener.go`), a per-peer go-coap `client.Conn`, that connection's queue and goroutine, `Binding.processUDP`, go-coap's dedup and block-wise layers, and `Binding.serveCoAP`, into `Server.HandleUplink` or `AcceptNotification`.

**Two goroutines per peer** (`TestGoroutinesPerDevice`), both go-coap's:

1. its connection goroutine, which since #996 only waits in `udpConn.Read` until the connection closes;
2. its `ReceivedMessageReader`.

### 1.1 Behaviour to keep, and where it lives

| Behaviour | Today | Lean path |
|---|---|---|
| **Dedup and response cache** (RFC 7252 §4.5) | go-coap, per connection: 1,024 encoded replies for 247 s (EXCHANGE_LIFETIME). It remembers the message IDs of evicted ones | Must build (§2.6) |
| **No ACK when a notification could not be stored** | `abortNotification` panic skips go-coap's ACK and cache | Must build, as a return value |
| **CON retransmission** of reads, writes, executes, observes | go-coap, driven every 100 ms by `internal/coapdo` while a request is in flight | Must build |
| **One outstanding request per peer** (NSTART=1) | go-coap | Must build |
| **Token and message ID matching**, piggybacked and separate responses | go-coap | Must build |
| **Observe order** (RFC 7641 §3.4) | Our core: `NoteNotification` on arrival, `newerNotification` on delivery | Call both with the arrival time (`Message.Received`), see §2.8 |
| **Who may send from an unknown address** | Our listener: `udpListener.admit` | Must port (§2.2) |
| **Reset for an unknown observation** (OBS-02), CON and NON | `udpListener.admit` and `processUDP` | Must port |
| **Large notifications** (RFC 7959 §2.6) | Ours: `notification.go`, `transfers.go` | Port the rules (§2.8), without their goroutine |
| **Block1 uploads from devices** | Our `block1.go`: key is peer, method, path, Request-Tag; 1 MiB cap | Reuse, after removing its go-coap types |
| **Block1 to devices** (firmware push, large writes) | go-coap, 512-byte blocks, plus our Request-Tag | Must build |
| **Block2 from devices** (large reads) | go-coap | Must build |
| **Block2 firmware download** | `fota.FileServer`, its own listener on 5693 | Not affected |
| **Queue mode**: send only when awake, one at a time (QM-02) | Our core: `server/queue.go` | Nothing: keep the peer reachable while registered |
| **Reply before follow-up actions** (GEN-10) | Binding runs `after` once the reply is written | Must keep the order |
| **Idle peers** dropped after 16 s unless registered | go-coap monitor plus `keepconn.go` | Must build (§2.5) |
| **Reply from the address the device used**; multicast ignored | Our listener | Must port (§2.3) |
| **OSCORE** | `OSCORE.intercept` on go-coap types; `HandleCoAP` for other bindings | A variant of `HandleCoAP` (§2.8) |
| **Plain requests for an OSCORE endpoint get 4.01** | `OSCORE.guard` | Call it from phase 2 (§2.8) |
| **Shutdown** waits for handlers and `after` | `Binding.gate`, `processUDP` | Must keep (§2.9) |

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
| A composite read whose path list exceeds one block failed | #993 | `TestCompositeReadWithLongPathList` |
| No cap on peers without a registration (#997) | #1021 | `TestAddressSpray` and others, see §4.3 |
| The token of a DTLS device's observation was accepted over plain UDP (#998) | #1009 | `TestNotificationNeedsSecurityOfObservation` |
| A registered OSCORE device counted as unregistered and became unreachable when idle (#1005) | #1006 | `TestIdleDeviceReachableForLifetime` |
| A slow Register blocked Updates of other devices (#1010, in the core) | #1018 | `TestSlowAdmissionDoesNotBlockRegisteredDevices` |

Still open on the current path, and not to be copied:

| Issue | Lean path |
|---|---|
| [#1008](https://github.com/fiumaralabs/lwm2m/issues/1008): a Read fails although its separate response arrived, if the ACK was lost | The response ends the request (§2.7) |
| [#1011](https://github.com/fiumaralabs/lwm2m/issues/1011): a 4.13 that asks for smaller blocks ends a Block1 transfer | Continue in the smaller size (§2.8) |
| [#1012](https://github.com/fiumaralabs/lwm2m/issues/1012): on Linux, requests to a local network's broadcast address are accepted | Ignore them (§2.3) |
| [#1003](https://github.com/fiumaralabs/lwm2m/issues/1003): Read p99 went from 0.952 to 1.10 ms since v0.1.0. No single PR explains it. The memory part of that issue is explained: go-coap's larger objects (#993) and the goroutine of #996, neither of which the lean path has | Open question, followed in #1003. The Read gate compares with the better of our two builds, so it does not hide this |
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
- **Lock order:** shard, then peer, then the work queue (§2.5). Never call the core, a store or a socket with either held. The prototype calls `Registered` under the shard lock.
- **Peer contents:** address, cached identity, dedup entries, message ID counter, pending exchanges, inbound queue. Exchange state is allocated on the first downlink, so a device that only sends Updates stays small.
- **Identity:** `server.Peer` values are compared by the core, so a peer is one pointer for its lifetime.

**Who gets a peer.** The rules of #996, plus #998. Everything that does not create a peer is answered without keeping state, with a reply no larger than the datagram.

| First message from an unknown address | Result |
|---|---|
| Request, CON or NON | New peer |
| Notification, CON or NON, with the token of an active observation **set up over plain UDP** | New peer; delivered; a CON is acknowledged at the new address |
| Notification with any other token, including that of a DTLS observation | Reset |
| Any other CON: ping, malformed token, reserved code | Reset |
| ACK, Reset, any other NON, not CoAP version 1 | Ignored |

"Notification" here means a CON or NON with any response code (2.xx to 5.xx), because an error notification has no Observe option.

A notification for an OSCORE observation must also pass OSCORE verification; the token alone is not enough. The security-mode check also applies to a known peer. The core has both parts since #1009: `Server.ObservationIdentity` and `Identity.SameSecurity`.

A message with the OSCORE option is the exception until phase 4: §2.8 decides what happens to it, before this table.

DTLS would key on CID first and address second, as `dtlscoap/demux.go` does. The table should not assume that the key is an address, but v1 does not add a CID index.

### 2.3 Sockets and replies

- **Linux:** one `SO_REUSEPORT` socket per reader, `GOMAXPROCS` readers by default. The kernel hashes addresses and ports, so a device stays on one socket while the socket set is unchanged. Correctness must not depend on that.
- **Other systems:** one reader. `SO_REUSEPORT` does not balance UDP the same way on macOS.
- **Replies** go out on the socket the peer last arrived on. Every socket has the same local port, so a NAT sees the same flow whichever one sends.
- **Source address:** on a wildcard bind (the default, `:5683`) the kernel may choose another local IP for the reply. Devices with connected sockets drop that, and Leshan's client answers 5.00 to requests from an unknown address. So read the destination with `IP_PKTINFO`/`IPV6_PKTINFO` and set it on send, as `udplistener.go` does through go-coap. Skip this when bound to one address.
- **Multicast and broadcast** destinations are ignored. That includes the broadcast addresses of local networks, such as 172.17.255.255, which the current path accepts on Linux (#1012). `ControlMessage.IsGroup` does not know those; they have to be read from the interfaces, as go-coap's `udp/server/broadcast.go` does.
- **Second daemon on the same port:** today it fails to start. With `SO_REUSEPORT`, two processes of the same user would silently split the traffic. Do a plain test bind first and fail if it is taken. Two daemons that start at the same moment can still both pass; the flag's documentation says so, and v1 adds no lock.

[bench] 50k registrations with the prototype, local VM, 2 cores, 2 runs each:

| Setup | reg/s |
|---|---|
| 4 readers, one shared socket | 56.8k / 63.2k |
| 2 readers, `SO_REUSEPORT` | 73.6k / 84.2k |
| 2 readers, `SO_REUSEPORT`, batches of 32 | 64.9k / 92.1k |
| 4 readers, `SO_REUSEPORT` | 88.4k / 89.6k |

**Batching (`recvmmsg`/`sendmmsg`): not in v1.** The two batch runs differ too much to show a gain. Syscalls are about a third of the prototype's CPU, so it is the first thing to try if the target is missed. `golang.org/x/net` is already an indirect dependency.

### 2.4 Who does the work

**Readers do everything that cannot block:** decode, find the peer, answer duplicates, pings and Resets, match ACKs and responses to waiting exchanges. The only core functions they call are lookups in memory: `Registered`, `ObservationIdentity`, and `NoteNotification`, the last one only after the message has its queue place (§2.6).

**Workers run the core:** requests and notifications. They can block on SQLite, PostgreSQL or the admission service (5 s by default, 30 s at most). On a reader that would also delay ACKs, and so cause retransmissions.

The alternative, core on the reader, is what the prototype measured. The hand-off cost is unknown, so phase 2 measures both. **Rule: if the pool meets the phase 2 gate, delete the inline mode.** If only inline meets it, allow inline solely when every store is in memory, and bring that back for review.

**Order per peer:** one message at a time, in arrival order, as now. Each peer has a queue of up to 16 messages and is owned by at most one worker, so one device can never hold more than one.

### 2.5 Limits and overload

| Limit | Default [estimate] | When full |
|---|---|---|
| Messages queued per peer | 16 | Drop the datagram |
| Messages queued in total | 8,192, of which new traffic may use 4,096, and Registers 2,048 of those | Drop the datagram |
| Registers per endpoint name; Updates and De-registers per location and class | 1 on a worker and 4 waiting | Drop the datagram, see below |
| Workers | 256, of which new traffic may use 192, and Registers 64 of those | Queue |
| Stored replies per peer | 32, and 4 KiB | Drop the oldest finished reply, keep its message ID (§2.6) |
| Memory for dedup, all peers | 256 MiB, of which unregistered peers may use 64 MiB | Drop stored replies; if the message IDs alone do not fit, the datagram (§2.6) |
| Peers without a registration | 100,000 | Drop the longest idle one that may be dropped, see below |
| Block1 bodies, total | 64 MiB | 4.13 or 5.03 |

Dropping a CON without an ACK is safe **because a dropped message leaves no trace** (§2.6): the device retransmits with backoff, and that copy is treated as new. ACKs and responses never queue behind requests. Every drop increments a counter on `/metrics`.

**Slow store calls.** Today a slow call holds up one device. With a shared pool, 256 slow calls would hold up all of them: at 5 s each, about 51 requests/s remain. So traffic has classes, each with a limit on queue places and workers:

- **Registers**, from any peer: at most 64 workers. Only they call the admission service.
- **Other new traffic:** everything else from a peer without a registration. Together with the Registers at most 192 workers.
- **Established:** the rest. No limit, and 64 workers and 4,096 places that nothing else can take.

A slow admission service therefore holds 64 workers at most and leaves 192 for everyone else. A large notification reserves its queue place before it is acknowledged, because the device will not send it again.

A protected request has an encrypted path. From an unregistered peer it counts as a Register, otherwise as established. When a worker has decrypted one (phase 4) and it is a Register beyond the limit for Registers, it goes back to the queue instead of waiting on that worker.

**The admission limit (#1018).** The core lets `-max-concurrent-admissions` Registers, 64 by default and over all bindings together, into `Authorize` and the store. Others wait inside `HandleUplink`, which on the lean path would hold a worker for up to 60 s. So:

- **The workers for Registers are as many as that setting**, not a constant. With N for the setting, the pool has N + 192 workers and new traffic may use N + 128; the table shows N = 64. Otherwise raising the setting would have no effect on the lean path. Registers then wait in the queue. One holds a worker while it waits only if other bindings have taken the slots, or if another request for the same endpoint is being handled; the next rule keeps that to one worker per name.
- **The 60 s count from the datagram's arrival.** The core counts from the call, so time in the queue would come on top, and the 5.03 could come after the 93 s in which a device gives up. So phase 2 needs a small core change: the adapter sets `Message.Received` for Registers too, and the core counts from that. The clock is `time.Now`, which `acquireAdmission` uses, not `Config.Now`, which notifications keep. The core checks the time after the replay lookup, so that a repeated Register still gets its 2.01, and before it takes a free slot. If the 60 s have passed, it answers 5.03 and the Register has no effect.
- **The lock is per endpoint.** A Register waits only for a Register, Update or De-register of the same endpoint, and the other way round. Before #1018, 64 shared locks would have let slow Registers block established workers too, whatever the classes.

**One endpoint name, one worker.** Registers for one name run one at a time anyway, because of that lock. If each waited for it on a worker, 64 of them would stop all other devices from registering. In the review's model of a plain queue (1,000 Registers/s for one name from many addresses, 5 ms per commit), 0 of 20 other devices registered before the flood ended [probe]. So they wait in the queue, without a worker:

- **A line per name.** The reader takes the name from `ep`, without a store. A Register joins the line of its name when it is the first message in its peer's queue. The first in line gets the name's **turn** together with a worker, and keeps both until it is done. Names with a Register waiting take turns, so a busy name goes to the back after each one. A line exists only while it is in use. A Register without `ep` needs no line: the core refuses it before the lock.
- **At most 4 wait per name** [estimate], counted from arrival. A device has one Register outstanding; the rest is room for a restart or a new address.
- **The excess is dropped without an answer**, and counted on `/metrics`. A 5.03 would end the exchange, so that a retransmission gets the same 5.03, and it would need an entry and a stored reply for each message of a flood, sent to addresses that may be forged. After a drop the device sends the same message again, up to 4 times within 45 s, and that is treated as new.
- **Duplicates come first (§2.6).** A copy of a Register that waits or runs is found by its message ID and takes no second place.
- **Order: turn, worker, endpoint lock, admission slot.** Each is taken only by a Register that has the ones before it, so there is no deadlock, and a name has at most one slot. If another binding holds the lock or the slots, one worker per name waits, not more.

One name therefore takes at most 1 of the 64 workers and 4 of the 2,048 places. Another device waits for a free worker as if the busy name were one ordinary device. In the same model with this rule, all 20 registered within 7 ms, also when the busy name's commit took 3 s [probe, `b14717e`, macOS]. With `-max-concurrent-admissions 1` there is one worker, and each other Register can have one of the busy name before it.

What remains: **such a flood locks out the device with that name.** The threshold is one Register per commit time. At 5 ms per commit the device always got through at 100 forged Registers/s, but at 200/s a transmission was accepted in 2% of the cases, which leaves it about 7% over its 5 transmissions, and at 500/s about 2% [probe, [re-review of #1035](https://github.com/fiumaralabs/lwm2m/pull/1035#issuecomment-8284011159)]. With an admission service that takes 5 s, about one forged Register per 5 s should be enough (calculated, not run). The damage stays with that one name. On NoSec the sender could replace its registration anyway; forged NoSec Registers are followed in [#1024](https://github.com/fiumaralabs/lwm2m/issues/1024). A flood over many names is not stopped by this rule: at 5 ms per commit it takes about 12,800 Registers/s to keep 64 workers busy.

**Updates and De-registers** wait for the same lock, before the core checks who sent them. While a Register for an endpoint hung, 128 Updates for its location from other addresses all waited [probe]; on the lean path they would hold all workers of the other new traffic. So they follow the same rule, with the location as the name and **one line per location and class**. Otherwise an Update from the device itself, which is established traffic, could stand behind one from an unknown address, and wait for a worker of the new traffic although 64 are reserved for it. A location therefore holds at most two workers.

**Protected requests from unregistered peers** (phase 4) use the key ID in the OSCORE option as the name, which the reader can see. The excess must be dropped before decryption: after it the sequence number is used, and a retransmission would be a replay.

**After a restart every device is new traffic.** Registrations come back from SQLite or PostgreSQL, but `Registered` is false for each peer until its first Register or Update has been stored. That is why other new traffic has a limit of its own: an Update from a returning device needs no admission, and must not queue behind Registers that wait for it. A spoofed Update can use the same workers. For an unknown location that is only the lookup that finds no registration. For a known one, which is random and so takes someone who can read the traffic, it also waits for the endpoint's lock, on at most one worker per location.

- With the memory store all registrations are gone. Updates get 4.04 and the devices register again, 64 at a time.
- With PostgreSQL the limit is the pool, not the workers: 20 connections (`-postgres-max-conns`) at 5 ms per request are 4,000 requests/s, or 25 s for 100,000 devices [estimate]. SQLite has one connection.
- What does not fit in the queue is dropped without a trace and sent again, within 45 s for a CON.
- Protected requests of returning OSCORE devices share the limit of the Registers until their first one succeeds.

Phase 2 measures how long 50,000 devices take to return. It is not a gate.

None of this helps when the store that every request needs is itself slow. Then all devices wait, and the queue fills and drops. A wait for a PostgreSQL connection has no time limit today; #1033 (open) adds one of 10 s per store call. Readers keep answering pings and duplicates, and keep matching responses to our own requests. The device's backoff is the backpressure.

**When is a peer registered?** When the core has a live registration for the peer itself **or for an OSCORE peer on top of it**. The core registers the `oscorePeer`, so `Registered(transport peer)` alone is false for an OSCORE device. The adapter answers this question in one function, which the cap, the idle check and the traffic classes all use. The current path does this in `coapPeer.registered()` (#1006), and the core reports changes through `server.RegistrationPeer` (#1021).

**Peers without a registration** (#997, merged as #1021): registered peers do not count towards the cap. The setting is `-max-unregistered-peers`, 100,000 per listener by default, for both paths. A device that notifies from a new address counts as unregistered until it registers there; if its peer is dropped, its next notification creates a new one.

**Neither the cap nor the idle check (16 s) drops a peer that:**

1. is registered;
2. has a message queued or running, including its `after`, or an exchange pending. An unfinished Block1 upload does not protect a peer, or a spray of first blocks would fill the cap. `Registered` becomes true when the registration is stored, so without this rule a spray could drop a device while it registers;
3. *(idle check only)* had a successful request or a stored notification in the last 247 s. Dropping it would forget message IDs that matter (§2.6);
4. *(idle check only)* had a request from us in the last 247 s, so that our own message IDs are not reused (§2.7).

**At the cap only rules 1 and 2 hold** (#997, #1007). With rules 3 and 4, registering one endpoint from many addresses would leave peers that cannot be dropped for 247 s, and about 405 Registers/s would block every new address. The cost is that, at the cap, a late copy of a request from a dropped peer can be handled again. The current path has that at any time, since it closes idle peers after 16 s. `TestRegisterFromManyAddresses` checks this rule.

As on the current path, one new address looks at no more than 16 peers, longest idle first, so that it costs constant time. If none of them may be dropped, the datagram from the new address is, without a trace. That should be rare: rule 2 protects only peers with a message queued or running, which the limits above keep near 4,300, and those with a request of ours in flight.

The check never holds a lock while it calls the core: see that the peer is idle, release the lock, ask whether it is registered, take the lock again, and remove the peer only if nothing arrived in between. (The current path does ask `Registered`, a lookup in memory, under its lock. A message that arrives after a peer was chosen is dropped without a trace, so that a Register cannot succeed on a peer that is being removed.)

**Buffers:** each reader has one 64 KiB read buffer. A message for a worker is copied into a pooled 2 KiB buffer, or a larger one if needed. The buffer returns to the pool after the reply is sent. Anything the core keeps must be copied; race tests plus overwriting returned buffers in test builds check this.

### 2.6 Dedup

**Rule: a message ID that had an effect is remembered for EXCHANGE_LIFETIME (247 s from arrival; at least 216 s for very busy peers, see below). If there is no room to remember a new one, the message is not processed.** So running out of memory can cost a request, but never a second effect.

A second effect remains possible in three cases, all as today: after a restart, after the peer was dropped at the cap (§2.5), and when a device repeats a request from a new address. RFC 7252 §4.5 identifies a duplicate by its source, so the last one is a new message.

An entry is the message ID, its expiry, and a state: in progress, finished with a stored reply, or finished without one. **An entry in progress does not expire**, however long its handler runs; if the 247 s have passed by then, it goes when the handler is done. A peer has at most 17 of them (16 queued, one running), and they are kept apart from the bitmaps described below, which forget by age.

**A message arrives.** The reader first reserves memory for an entry, before it takes the peer's lock. Then, under that lock, in this order:

1. Look up the message ID. A duplicate is answered as below, also if there was no memory. It gives the memory back and counts towards no limit.
2. Reserve a place in the peer's queue, one in the total queue, and for a Register, Update or De-register one in its line (§2.5). If any of these or the memory fails: release the others, **record nothing** and drop the datagram. A retransmission is then a new message.
3. Otherwise add the entry as "in progress" and queue the message, in the same critical section. Nothing after this point can drop it.

**A notification: reserve, then note, then acknowledge.** `NoteNotification` leaves a trace in the core. If a large notification were noted and then dropped on a full queue, its retransmission would be "not newer": acknowledged, ignored, and the value lost. So step 3 only marks it and keeps its place. Then, without the lock:

1. Call `NoteNotification`.
2. Small: queue it in its place. The worker stores it, and the ACK follows.
3. Large: acknowledge it, mark it finished, and give back its place in the peer's queue. If it is the newest, its transfer keeps a place until a worker has delivered the whole (§2.8). That must not be one of the 8,192: 50,000 devices with one large notification per minute and 10 s per transfer would need about 8,300 [estimate], and Updates would be dropped while workers are idle. **Transfers need a limit of their own before phase 4 starts** (§6). It cannot keep one of the peer's 16, because a device may have more observations than that (`TestLargeNotificationsOfManyObservations` has 20).

**A duplicate:**

| State | Answer |
|---|---|
| In progress | None. The reply is on its way |
| Finished, reply stored | The stored reply |
| Finished, reply dropped, was a notification | Empty ACK for a CON, nothing for a NON |
| Finished, reply dropped, was a request | None, and a counter. An Empty ACK would promise a separate response that never comes |

**A repeated NON request also gets the stored reply**, as with go-coap. This is deliberate: RFC 7252 §4.5 says a server SHOULD ignore it silently, but the first reply may have been lost, and both paths should behave the same. The tests accept either.

**No reply to a repeated CON request whose reply was dropped** is deliberate too. RFC 7252 §4.5 says each copy SHOULD be acknowledged, but the original answer is gone, and by then the device has normally moved on.

If a notification could not be stored, remove the entry and send nothing, so the retry is processed (`TestNotifyFailureDoesNotCacheACK`).

This runs **before** Block1 reassembly. CON and NON have the same 247 s, as in go-coap; RFC 7252 asks 145 s for NON.

**Why 32 replies are enough, and 32 IDs are not.** A reply only matters to a device that still waits for it, and with NSTART=1 that is the latest CON. An ID matters for as long as the network can deliver a copy, and NSTART says nothing about NON. go-coap keeps 1,024 replies and remembers evicted IDs: a Send repeated after 40 and after 1,100 newer ones has no second effect (`TestLateDuplicateHasNoEffect`). The lean path keeps that. The difference is that a CON repeated after more than 32 newer messages gets no reply, where go-coap still has one for up to 1,024.

**Storing the IDs:** a ring in order of arrival, 8 bytes per ID, that grows as needed and is searched linearly. Above 1,024 live IDs (more than 4 messages/s for 247 s) the peer switches to go-coap's layout: 8 bitmaps of the whole ID space, one per 31 s, and one for notifications. That is a fixed 72 KiB and never fills up. It forgets an ID up to 31 s early, so after 216 s at the soonest; with the RFC's parameters the last copy arrives within 145 s.

| Device sends | IDs kept | Memory per peer, with replies [estimate] |
|---|---|---|
| One message per 60 s | 5 | 0.5 KB |
| One per 6 s | 42 | 3.5 KB |
| One per 2 s | 124 | 4.2 KB |
| 4 per second | 1,024 | 11 KB |
| More | all | 75 KB, the maximum |

This assumes about 100 bytes per small reply, including overhead. At 10,000 devices with one Update per 60 s, the memory gate's load, it is about 5 MB.

**When the memory is full, stored replies go first**, the oldest within a shard before the others. A message is refused only if the IDs alone do not fit. Unregistered peers follow the same rule within their 64 MiB. A reader reserves memory before it takes the peer's lock, and frees replies one shard at a time, so it never holds the locks of two peers.

- **Why:** a refusal lasts. IDs expire after 216-247 s, but a device gives up after at most 93 s, so its Update is lost, not delayed. A dropped reply only costs something if the device still waits for it.
- **How much it helps [estimate]:** at one message per 6 s, replies are about 90% of the memory. 256 MiB is full at about 13,000 messages/s with replies, and at about 135,000 with IDs alone.
- **What remains:** about 3,600 peers that each send more than 4 messages/s fill it with bitmaps. Then new IDs are refused, and the counter on `/metrics` shows it.

**Dropped peers.** Dropping a peer drops its IDs. That is safe for the peers that the idle check of §2.5 drops (at the cap it is a trade-off, see there): none of their messages had an effect in the last 247 s, so a late copy repeats nothing.

A restart loses all entries, as today. After it, only the durable registration store and the receipt store recognise a duplicate.

### 2.7 Exchanges and timers

- **Retransmission** (RFC 7252 §4.2, as #994): first timeout random in 2-3 s, doubling, at most 4 retransmissions, so the last one is sent within 45 s and the request fails within 93 s. An empty ACK stops it; the caller's context then bounds the wait.
- **Matching:** ACK and Reset by message ID, and a piggybacked response must also carry our token. A separate response matches by token, and may arrive before its ACK or without one. Either way it completes the request and ends its retransmission; go-coap keeps waiting for the ACK (#1008). Only ACK and Reset match by message ID, so a device's own IDs cannot collide with ours.
- **Observe requests** share their token with the notifications. The first final response with that token completes the request, whether it is an ACK, a CON or a NON, and even if the device meant it as a notification. A 2.31, or a block with more to follow and no Observe option, is not final. Every later CON or NON with the token is a notification; a late ACK only ends the retransmission. `isNotification` and `endsObserveRequest` do this today.
- **Message IDs** start at a random value per peer and count up. A peer that had a request from us stays in the table, with its counter, until 247 s after its last exchange. So a peer created later at the same address does not reuse recent IDs.
- **Delivery** to a waiting caller never blocks the reader: a one-slot channel, later copies dropped.
- **Cancelling** a request ends its wait and its retransmissions and frees the peer's request slot. It **never interrupts a write**: no deadline is set on the shared socket for one request, and the peer stays. (#994 fixed the DTLS version of this, where a cancelled Read closed the session.)
- **Errors:** a timeout must satisfy `errors.Is(err, context.DeadlineExceeded)`, because `operations/executor.go` uses that to report `timeout` rather than `failed`. A Reset returns its own error immediately.

**Timers:** one timing wheel per listener (100 ms ticks) holds retransmissions and block transfers. Only active exchanges are on it. Idle peers and old dedup entries are swept one shard per tick, so there is no pass over all peers at once. `time.AfterFunc` per exchange would also work; the wheel is preferred because tests can drive it with a fake clock.

### 2.8 Block-wise and OSCORE

**To devices (Block1):** 512-byte blocks by default, Request-Tag on each, a new message ID per block. Follow a smaller size in the device's 2.31 or 4.13 (the current path does not follow a 4.13, #1011). A 4.13 without a smaller size goes to the caller. Must work for PUT, POST, FETCH and iPATCH.

**From devices (Block2):** request following blocks with the same options, check the ETag, cap the total size.

**Small notifications:** call `NoteNotification` once the queue place is reserved (§2.6), because it ends an older transfer, but **ignore its result**. A retry after a failed store has the same Observe value, so it is "not newer"; dropping it for that reason would acknowledge a value that was never stored. The core checks the order when it stores.

**Large notifications** follow the rules of #994:

- Reserve the queue place, note it, acknowledge, then fetch (§2.6). The ACK comes before the fetch because a device may not answer requests before it has it. If fetching or storing then fails, the value is lost and logged.
- Check the order before the ACK and the fetch, with the result of `NoteNotification`. An older notification is acknowledged and ignored. The 128 s of RFC 7641 §3.4 count from arrival, not from delivery.
- At most one transfer per observation. A newer notification, large or small, ends the older transfer at once; so does the end of the observation. A peer's transfers run one after the other.
- Each block request is the observation's request without Observe and with a new token. Accept smaller blocks. A changed ETag, another offset, a larger block or a body above the limit ends the transfer.
- An unprotected notification for an OSCORE observation is dropped before anything is fetched.

A transfer is state on the timing wheel, not a goroutine. A worker delivers the complete message.

**OSCORE** plugs in through the existing `CoAPWire` interface, with two changes:

- `HandleCoAP` hides a failure to store a notification, and a replay that may be the retry of one (`ErrReplay`). The device would then get an ACK for lost data. SMS uses this exported method, so it keeps its signature and behaviour. The lean path gets a second method that takes the durable path of `intercept` and also returns an error. On an error: no ACK, and the dedup entry is removed.
- `wirePeer` entries are removed when a security context is replaced, but not when a peer goes away. That is fine for SMS numbers, but leaks with UDP addresses. Remove them with the peer.

**Until phase 4 the lean path has no OSCORE, but it must still refuse for OSCORE endpoints.** The daemon always enables the OSCORE layer with SQLite and PostgreSQL, and credentials can be added while it runs, so refusing to start is not enough. From phase 2:

| Message | Answer |
|---|---|
| Plain Register, Update or De-register for an endpoint with an OSCORE context | **4.01**, no effect. The adapter calls the existing `guard`, on a worker because it can read a store |
| The same, when the credential store cannot be read | 5.03, as today |
| Plain notification for an OSCORE observation (from phase 3) | Dropped, as today |
| Request with the OSCORE option | 4.02 for a CON, with a diagnostic payload that names the option; ignored for a NON: a critical option that is not supported (RFC 7252 §5.4.1). No effect |
| Notification with the OSCORE option | Dropped, without ACK or Reset. This row wins over "any other token: Reset" in §2.2, and creates no peer |

So an OSCORE device cannot use the lean path before phase 4, and nobody can register in its place. The daemon logs this at start when `lean` is chosen. Phase 4 replaces only the last two rows.

Dropping the protected notification does not save the observation: when the device's last retransmission times out, it has to remove it (RFC 7641 §4.5). Silence only avoids answering a message that the lean path cannot verify.

**Block-wise before phase 4** is refused too, and never taken for a complete message:

| Message | Answer |
|---|---|
| Request with Block1, such as a large Register or Send, also if it is the only block | 4.02 for a CON, with a diagnostic payload; ignored for a NON. No effect, and nothing of the body is kept |
| Response with Block2 and more to follow (phase 3) | The Read or Observe fails with an error of its own |
| Notification with Block2 and more to follow (phase 3) | Acknowledged, logged, not delivered |
| Request to a device with a body above one block (phase 3) | Fails before anything is sent |

The daemon logs this at start too. A device whose Register needs Block1 cannot register on `lean` before phase 4: according to the review of #1035, Zephyr, Wakaama, Anjay and Leshan all treat the 4.02 as a failed registration [code].

### 2.9 Shutdown

In this order:

1. Mark the listener closed. Readers stop; the sockets stay open for sending.
2. Waiting `Exchange` calls and block transfers fail at once with `net.ErrClosed`.
3. Queued messages that no worker has started are discarded without an ACK. The device retransmits, to the next process if it is up by then.
4. Running handlers finish, send their reply and run `after`. A Register that waits for an admission slot taken by another binding can delay this by up to 60 s, as today: `lwm2md` closes the listeners before the core, which ends that wait.
5. Stop the timer, then close the sockets.

`Shutdown(ctx)` returns when `ctx` ends, and the rest continues in the background. A later call can wait for it, as today.

## 3. DTLS

pion also works with goroutines per connection. **A registered DTLS peer costs 5:** three in pion (handshake state machine, record reader, CID path reader) and two in go-coap (connection loop, message reader). The probe on `e869722` found 6 and #1004 removed ours; it has not been counted again.

| Option | Goroutines per peer | Cost and risk |
|---|---|---|
| **A. Keep it as is** | 5 | None. No gain |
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
- Tests of go-coap internals get `//go:build !leanudp` and a lean counterpart: `TestUDPAdmission` constructs `udpListener` directly, and `TestGoroutinesPerDevice` and `TestOSCOREPeerForgottenOnClose` close go-coap connections. The phase 1 tests use two things inside the transport, `openPeers` and `held.idle`, and those in `peerlimit_test.go` and `idle_registered_test.go` also use go-coap connections (`transportConn`, `idleCheck`). The lean path needs its own version of these helpers.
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
| 2 | `./internal/coapudp`, and a `-run` list: the [phase 2 gate](#phase-2-gate-tests) in `./transport/coap`, and the [request-path tests](#phase-2-gate-tests) in `./server` |
| 3 | Those two packages whole, with a `-skip` list for block-wise and OSCORE. The refusals stay in. A second step without `-race` runs `TestMoreClientsThanDefaultConnectionLimit/udp` |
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
| More than 4,096 devices | `TestMoreClientsThanDefaultConnectionLimit` | Yes, but skipped with `-race`, so CI does not run it today. `test-lean` will, from phase 3 |
| Cancelled requests | `TestCancelledRequestKeepsConnection` (DTLS, TCP, TLS), `TestSupersededTransferKeepsDTLSSession` | No plain UDP case |
| Failed store: no ACK (older) | `TestNotifyFailureDoesNotCacheACK` | Yes |
| Plain requests for an OSCORE endpoint (older) | `TestOSCOREErrors` (its last part), `TestOSCOREInvalidStoredContextRejectsPlainRegister`, `TestOSCOREFailedLookupAnswersUnavailable` | The last two from phase 2, the first from phase 4 |
| Block-wise without loss (older) | `TestBlockwise`, `TestRequestTagOnBlockwise`, `TestBlock1Uses512ByteBlocks`, `TestBlock1NewTokenPerBlock`, `TestBlock1BodyCaps`, `TestBlock2ConfiguredSize` | Yes |
| Separate responses, QM-07 (older) | `TestSeparateResponses` in `server` | Yes |

**What phase 1 added** (#1013 to #1017), with the tests of the fixes (#1006, #1009, #1021). All are in `transport/coap` and pass on the current path, except the four [skipped ones](#skipped-tests). The fault tests use `udpProxy.inject`, which loses, duplicates and delays datagrams and prints its seed on failure.

Phase 2 has no requests to devices, so a test that reads from a device cannot gate it. Which ones do was checked by running them with such requests switched off on plain UDP [probe, `ec450d8`, macOS]; for `TestOneDeviceOnTwoServerAddresses` (Linux only) and `TestSilentDeviceTimesOut` it was read from the code. The tests in `./server` were checked the same way on `b14717e`.

#### Phase 2 gate: tests

These must pass on the lean path, with `-race` and on Linux, before phase 3 starts. Of a test that also runs over DTLS, only the UDP half counts.

| Area | Without requests to devices from the start | Their Read or Observe is now a test of its own |
|---|---|---|
| Dedup, COAP-07 (`udp_dedup_test.go`) | `TestRepeatedRequestHasOneEffect`, `TestDuplicateWhileHandlerRuns`, `TestLateDuplicateHasNoEffect`, `TestRequestsOverLossyNetwork` | `TestRequestsDroppedOnFullQueue` |
| Messages and addresses (`udp_peers_test.go`, `udp_rebind_test.go`, `rfc_conformance_test.go`) | `TestPingGetsReset`, `TestMulticastRequestIsIgnored`, `TestLargeUDPDatagram`, `TestNoConnectionLimit`, `TestDTLSTokenTakesNoUDPConnection`; `TestBroadcastRequestIsIgnored`, without its skip | `TestFirstDatagramFromAddress`, `TestMalformedCONGetsReset`, `TestMalformedDatagramKeepsPeer`, `TestIdleUDPPeers`, `TestOneDeviceOnTwoServerAddresses`, `TestReplySourceAddress` |
| Cap (`peerlimit_test.go`) | `TestPeerLimitCountsUnfinishedRegisters`, `TestPeerLimitTwoEndpointsOnOneAddress`, `TestPeerLimitAfterDeregister` | `TestRegisterFromManyAddresses`, `TestPeerLimitSparesBusyPeers`, `TestAddressSpray` |
| Overload and shutdown (`udp_overload_test.go`) | `TestBusyDevicesDoNotSlowOthers` | `TestSlowLookupsDoNotBlockRegisteredDevices`, `TestSlowAdmissionDoesNotBlockRegisteredDevices`, `TestUDPShutdownUnderLoad` |
| Request path in `./server` | `TestRegisterRejectsBadParameters`, `TestRegisterVersions`, `TestUpdate`, `TestNoSecAddressChange`, `TestRegisterForbidden`, `TestProfileIDs`, `TestSpecExampleFlow`, `TestRevokedPeerRegisterAndUpdateForbidden`, `TestImplicitDeregistration`, `TestRegisterBurstAndURNs`, `TestSend`, `TestRegisterContextAcrossMessageIDs`, `TestStoreOutageAnswersUnavailable`, `TestSecurityOutageAnswersUnavailable`, `TestRegisteredCountsRegistrations`, `TestReplacedSessionIsNotRegistered`, `TestUpdateMovesSession` | `TestRegisterAllParameters`, `TestReRegisterReplaces`, `TestLifetimeExpiry`, `TestDeregister` |
| OSCORE endpoints refused | `TestPlainRequestsForOSCOREEndpoint`, `TestOSCOREInvalidStoredContextRejectsPlainRegister`, `TestOSCOREFailedLookupAnswersUnavailable` | |

The first PR of phase 2 did the moves of the last column, as a tests-only change that passes on go-coap. With requests to devices switched off on plain UDP, every test in the table passes and every one that was split off fails [probe, macOS]. The split-off tests gate phase 3: `TestReadAfterFullQueue`, `TestFirstNotificationFromAddress`, `TestReadAfterMalformedCON`, `TestReadAfterMalformedDatagram`, `TestReadAfterIdleTime`, `TestReadOnTwoServerAddresses`, `TestRequestSourceAddress`, `TestReadAfterRegisterFromManyAddresses`, `TestReadAfterBusyPeerAtLimit`, `TestReadDuringAddressSpray`, `TestReadDuringSlowLookups`, `TestReadDuringSlowAdmission`, `TestUDPShutdownEndsRequests`, and in `./server` `TestReadAfterRegister`, `TestReRegisterVoidsObservations`, `TestLifetimeExpiryVoidsObservations` and `TestDeregisterVoidsObservations`. Also in the phase 2 gate: the lean counterparts of `TestUDPAdmission` and `TestGoroutinesPerDevice`, and the phase 2 tests in the list "only for the lean path" below.

**Later phases:**

| Phase | Tests |
|---|---|
| 3 | The tests split off above, except the OSCORE part of `TestReadDuringAddressSpray`. `TestSeparateResponseOrder`, `TestNotificationBeforeObserveResponse`, `TestSilentDeviceTimesOut`, `TestOneRequestInFlight`, `TestCancelledReadFreesDevice`, `TestNotificationsOverLossyNetwork`, `TestRebindDuringRequest/read` (its queued Write is block-wise, so it needs a small one), `TestRequestRetransmissionBacksOff`, `TestResetFailsRequest`, `TestFullPeerQueueDoesNotBlockOthers`, `TestNotifyFailureDoesNotCacheACK`, `TestNotificationAfterRebind`, `TestUnknownAddressCannotNotify`, `TestNotificationNeedsSecurityOfObservation`, `TestIdleDeviceReachableForLifetime` (NoSec), `TestMoreClientsThanDefaultConnectionLimit` |
| 4 | `TestCompositeReadWithLongPathList`, `TestBlock1SmallerBlocks`, `TestReadETagChange`, `TestBlock1FromDeviceLosesEachBlock`, `TestBlock1ToDeviceLosesEachBlock`, `TestBlock2FromDeviceLosesEachBlock`, `TestRebindDuringRequest`, `TestRetransmittedFinalBlock1`, `TestAddressSprayWithBlock1`, the large notifications, and everything with OSCORE |

#### Skipped tests

| Test | Waits for | On the lean path |
|---|---|---|
| `TestBroadcastRequestIsIgnored` | #1012 | Phase 2 gate, on Linux |
| `TestSeparateResponseWithoutACK`, `TestNotificationInsteadOfObserveResponse` | #1008 | Phase 3 gate |
| `TestBlock1SmallerBlocksAfter413` | #1011 | Phase 4 gate |

The three open bugs do not hold up phase 2: the lean path has its own code there. The skip then applies to the current path only, so that the lean path has to pass.

**Only for the lean path**, written with it in phase 2 unless marked:

- **Fuzzing:** random datagram sequences against a listener. No panic, no stuck reader, bounded memory.
- **Leaks:** the goroutine count is the same at 1,000 and 50,000 peers. Peers, dedup entries and (phase 4) OSCORE entries return to zero after de-registration and expiry.
- **Timers** (phase 3): the RFC times with a fake clock.
- **Dedup limits**, with small limits and a fake clock: a dropped reply, the switch to bitmaps and full dedup memory never lead to a second effect. Full memory drops replies before it refuses a message, and a refused message is processed when it is sent again. A request whose handler runs for more than 247 s still has one effect.
- **One busy name:** `TestBusyNameDoesNotDelayOtherRegisters`, the flood of the #1035 review over real sockets. For 4 s, 1,000 Registers/s for one name from different ports, with 5 ms per commit. In the last 2 s, 20 other devices register. All 20 get a 2.01 to their first transmission, the median within 100 ms and each within 2 s. The same bound holds when the busy name's commit hangs. These parts must also pass on go-coap. Only on the lean path: the busy name never has more than one worker and one slot, or more than 4 waiting; copies of a waiting Register take no place; a dropped one gets its 2.01 when sent again after the flood.
- **One busy location:** 300 Updates for one location from other addresses, while a Register for that endpoint hangs, do not delay an Update of a device that returns after a restart beyond the same bound.
- **All workers stuck:** readers still answer pings and duplicates.
- **After a restart:** with 300 Registers stuck in admission, devices whose registration came from the store can send an Update.
- **Admission limit:** a Register that waited 60 s, in the queue or in the core, gets 5.03. Raising `-max-concurrent-admissions` raises the number of Registers at once.
- **Refused before phase 4:** a protected request and a request with Block1 get 4.02 and have no effect; a protected notification gets no answer.
- **A large notification dropped on a full queue** (phase 4): sent again, it is fetched and delivered.

`spec/README.md` has rows for RFC 7252 §4.5 (COAP-07), §4.7 (COAP-08) and §5.2.2 (COAP-09), so that `TestSpecCoverage` tracks them.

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

**The target in CPU.** The current path used 389% CPU for 24,112 registrations/s. Reaching 64,788 at the same CPU use allows **60 µs per registration, 37% of the current path** on that VM. There is no such number for the local VM, because the current path was never measured there. So the ccx33 decides, and local runs are only for development.

**Can the design do that?** Scaling the prototype by its ratio to v0.1.0 gives 46-52 µs on the second ccx33, or 70-85k registrations/s [estimate]. On the first one the same calculation gave 81-91k against a target of 78k. **This is an upper bound for the prototype, not a forecast for the lean path.** It applies the ratio between two VMs, measured on another server build, to a prototype that skips the worker hand-off, source addresses, full dedup and metrics. It may not fit.

**Where the current path spends it [bench]**, profile of the 50,000-client step on 2026-12-31. Groups overlap, so they do not add up. With the profiler on, a registration cost 176-181 µs, 371 allocations and 3 new goroutines (2 since #1004).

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

So what is left is mostly the per-connection model and the garbage it creates, which is what this design removes.

Our own code and the events are about 22% of the current path, or 36 µs. If they still cost that much on the lean path, 24 of the 60 µs remain for sockets (13 µs now), dedup, the hand-off and garbage collection. The prototype's profile suggests less, about 19-21 µs for the same code after scaling [estimate]. The two do not agree, and phase 2 will show which is right.

Places to find more:

1. `registerExchange` and `registerFingerprint` build JSON to hash it: about 6% of the prototype's CPU.
2. Batched syscalls (§2.3).
3. A dedicated parser (§2.1).

## 6. Plan

Every phase is several PRs of reviewable size, about 400 lines each. A phase starts when the previous gate is met. "Same VM" means the same machine on the same day, see [Benchmark rules](#benchmark-rules).

| Phase | Content | Gate |
|---|---|---|
| **0. Groundwork** | Merged: #977, #978, #979, #992, #1004 | **Closed with its gate not met**, see below |
| **1. Tests first** | Only tests: the missing ones of §4.3, on the current path | **Met**, with #1013 to #1017: the tests exist and pass on go-coap, except those [skipped](#skipped-tests) for a bug |
| **Fixes to the current path** | #997, #998, #1005 and #1010, each in its own PR with its test | **Met**: #1021, #1009, #1006 and #1018 are merged |
| **2. Request path** | Sockets, peers, dedup, workers, ping and Reset, shutdown, flag, `test-lean`, the refusals of §2.8. Register, Update, De-register, single-datagram Send | **ccx33: registrations/s at 50,000 clients at least Leshan 1.5.0's median.** Same goroutine count at 1k and 50k peers. The [phase 2 tests](#phase-2-gate-tests) pass |
| **3. Downlink** | Exchanges, timers, Observe | The phase 3 tests of §4.3 pass. Read p99 as in the final gate |
| **4. Block-wise and OSCORE** | First, as a prerequisite: a limit of their own for large transfers (§2.6). Then §2.8, at least four PRs: Block1 to devices, Block2 from devices, large notifications, OSCORE | `test-lean` on `./...` clean; peers 33/33 and Zephyr 66/66 on **both** paths |
| **5. Default** | Full benchmark, 24 h soak with loss, docs; then change the default | The final gate below |
| **6. Clean-up** | Remove `udplistener.go` and the plain-UDP use of go-coap from `transport/coap` one release later | No open regressions |
| **DTLS** | Measure PSK registrations, Updates and memory; then choose A or B | Separate design note |

If a phase 1 test fails on the current path, that is a bug there: it gets its own issue and PR.

**Phase 0's gate** was 1 goroutine per plain peer and 40k registrations/s on the local VM with go-coap.

- **Goroutines: not met.** It is 2, both go-coap's. Reaching 1 would mean more work on the path this design replaces, so the lean path has to do it.
- **40k on the local VM: not measured** after the merges. On the ccx33 the current path reached 24,112.

**Stop rule:** if a valid run misses the phase 2 gate, do **one round** of the three items in §5 and measure again. If that misses too, stop and review before phases 3 and 4. They are most of the risk and add no registration speed. If no valid run can be had at all, also stop and review, see below.

### Benchmark rules

Absolute numbers do not carry over between VMs: Leshan 1.5.0 reached 77,768 registrations/s on 2026-12-30 and 64,788 a day later on the same VM type. So every gate compares servers on one VM on one day. **78k stays the reference number of the first run, not a gate.**

- **Setup:** Hetzner ccx33, server pinned to vCPU 0-3 and generator to 4-7, fresh process per part, at least 3 repetitions, server order rotated, median with minimum and maximum.
- **Servers in every run:** lean path and go-coap path from the same commit, v0.1.0 (`cf090a2`, the commit both benchmark runs used; its server code is identical to the tag's) and Leshan 1.5.0. v0.1.0 is there so that a regression in the current path (#1003) does not loosen a gate. Phase 2 needs only the registration part.
- **Close results:** if the ranges of the lean path and its limit overlap, add 2 repetitions of both. The median of 5 decides.
- **Generator check:** measure the generator against a do-nothing responder before and after the servers. The lower of the two medians must be **at least 1.3 times** Leshan's median registrations/s.
- **No picking:** publish every run, also the invalid ones. A valid miss is not repeated, on this VM or another, without a code change.

The generator check can fail:

| | 2026-12-30 | 2026-12-31 |
|---|---|---|
| Generator ceiling at 50,000 clients, range | 123-139k | 57-74k |
| Lowest median | 131k | 66k |
| Needed: 1.3 × Leshan 1.5.0 | 101k | 84k |
| Valid | Yes | **No** |

So the 64,788 of the second run may be too low, and it could not have been used to pass phase 2.

**If the check fails**, the registration result is invalid. It neither passes nor misses the gate, and the next phase waits. The CPU, memory and Read results stay usable, because their load is fixed and far below the ceiling. Then, in this order, always repeating **all** servers and the generator check:

1. Rent another ccx33.
2. Raise the number of requests in flight (200 now). On 2026-12-31 the generator used only 2.0-2.4 of its 4 vCPU at its ceiling, so more cores alone may not help.
3. Give the generator more hardware: a larger VM, where the server stays on 4 vCPU and the generator gets the rest, or a second VM for the generator.
4. **If it still fails, stop and review**, as for a miss. The factor of 1.3 is never lowered to make a run count.

Steps 2 and 3 change the method, so their results are only compared within that run. With a second VM the traffic also crosses a network, for all servers.

### Final gate

Both limits must hold. "Best of ours" is the lower of the go-coap path and v0.1.0 in the same run. The last column applies the limits to the numbers of 2026-12-31, as an example.

| Measure | Against Leshan 1.5.0 | Against our own paths | 2026-12-31: Leshan / go-coap path / v0.1.0 | Limit there |
|---|---|---|---|---|
| Registrations/s at 50,000 clients | **at least 1.0×** | | 64,788 / 24,112 / 13,758 | 64,788 (run invalid, see above) |
| Failed requests | | 0 | 0 / 0 / 0 | 0 |
| CPU, 10,000 clients, one Update per 6 s | at most 1.3× | at most 0.6× best of ours | 28.5% / 66.4% / 89.1% | 37% |
| CPU, 10,000 clients, one Update per 60 s | at most 1.1× | at most 0.6× best of ours | 5.65% / 11.3% / 12.4% | 6.2% |
| Memory, 10,000 clients, one Update per 60 s | at most 0.3× | at most 0.5× best of ours | 726 / 594 / 413 MB | 207 MB |
| Read p99 at 1,000/s | at most 1.0×, a sanity check | at most 1.1× best of ours | 2.45 / 1.10 / 0.952 ms | 1.05 ms |

**Compared with the earlier absolute gates**, on the first run's numbers: the two CPU limits are slightly stricter (1.3× and 1.1× Leshan, were 1.33× and 1.13×). The memory limit is slightly **looser**: 209 MB, was 200 MB.

The CPU limit at one Update per 60 s is tight: the prototype scales to 6.0-6.7% [estimate].

Also: 10,000 clients with one Update per 2 s for 10 minutes. Memory must be flat after 5 minutes; the current path levels off after about 4.

The benchmark runs every server with default settings. Results measured with `-udp-transport lean` before it is the default must say so.

### Size [estimate]

| Part | Lines |
|---|---|
| Sockets, readers, source address | 350 |
| Peer table, admission, expiry | 350 |
| Dedup | 200 |
| Workers, limits, shutdown | 250 |
| Exchanges, timing wheel | 400 |
| Block1 to devices | 150 |
| Block2 from devices | 150 |
| Large notifications, and the `block1.go` refactor | 200 |
| Adapter, OSCORE, flag, metrics | 350 |
| **Product code** | **about 2,400** |
| **Tests**, on top of those that exist | **about 1,700** |

## 7. Risks

| Risk | Mitigation |
|---|---|
| The full path is slower than the prototype and misses the target | Measured in phase 2, with a stop rule |
| The generator, not the server, is the limit | Generator check in every run; an invalid run decides nothing, and four failed attempts end in a review |
| We own a CoAP message layer, and its bugs | Conformance and fault tests on both paths, fuzzing, three independent clients, go-coap as fallback |
| A fix lands on one path only | Same tests on both paths on every PR, in full from phase 4 |
| A blocked reader stalls thousands of devices | Readers only do lookups in memory and never do a blocking send; flood test |
| Slow store calls use up the shared workers | Registers take no more workers than the admission limit, one endpoint name takes one, and registered devices have a share of their own (§2.5); test with more stuck calls than workers. A store that is slow for everyone still slows everyone |
| A duplicate takes effect twice | IDs outlive replies, and no room means no processing (§2.6). Not covered: a restart, a new address, and a peer dropped at the cap |
| `lean` is switched on before it supports OSCORE | OSCORE endpoints are refused from phase 2 (§2.8) |
| Pooled buffers leak data between devices | Copy at the core boundary; race tests; overwrite returned buffers in tests |
| Loopback numbers do not hold on real networks | Soak with loss and delay; no claim beyond the benchmark setup |
| Spoofed source addresses fill the peer table | Cap on unregistered peers (#1021), which drops idle ones (§2.5). Plain CoAP has no address validation, as today |
| Someone who can read NoSec traffic copies a token and forges a notification | Unchanged from today: they can also forge the source address. OSCORE or DTLS prevents it |
| Two transports to maintain | Limited to phases 2-6; go-coap stays for DTLS and TCP in any case |

## 8. Decisions

The owner approved building #976 and decided on 2026-12-30 ([comment](https://github.com/fiumaralabs/lwm2m/pull/980#issuecomment-8236121334)):

1. **v1 is plain CoAP only.** DTLS stays on go-coap and pion (§3, option A).
2. **Fix the deviations of §1.2 on the current path too**, instead of copying them. **Done** ([#982](https://github.com/fiumaralabs/lwm2m/issues/982)):
   - **#993** (go-coap v3.10.0 and our changes around it): a Reset ends our request at once, a ping gets a Reset, a repeated final Block1 block gets the original response, a malformed datagram no longer closes the peer, a full queue no longer blocks other peers.
   - **#994**: retransmission timing, and notifications larger than one block.
3. **Stop rule kept:** if phase 2 misses the target after the three items in §5, stop and review before phases 3 and 4.

Changed since:

- The target of the stop rule and of the final gate was 78,000 registrations/s. It is now Leshan 1.5.0's median on the same VM on the same day, because the second VM was slower for every server.
- After the design review: the local CPU gate of phase 2 is gone, because it had no measured baseline. The limits against our own paths use the lower of the go-coap path and v0.1.0. The stop rule also covers a benchmark that stays invalid.
- After the second review (#1007) and phase 1: Registers have their own worker limit, which follows `-max-concurrent-admissions`, and returning devices no longer share it. Full dedup memory drops replies before messages. One endpoint name holds at most one worker (review of #1035). The benchmark gates and the stop rule are unchanged.
