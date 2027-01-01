# Health, readiness, and metrics

`lwm2md` exposes exact paths on its main `-http` listener, outside `/v1`
authentication and independent of the Leshan `-prefix`. They are not mounted
on the bootstrap HTTP listener. Empty `-http` disables these endpoints too.
Restrict access at the network/proxy boundary when needed.

- `GET /healthz`: plain-text `ok`, HTTP 200 while the process serves requests.
  Dependency failures do not affect liveness.
- `GET /readyz`: HTTP 503 until startup completes, then 200. Startup means all
  enabled device-facing listeners and both enabled HTTP listeners have bound
  successfully. Readiness is cleared as soon as shutdown cancellation is received,
  before HTTP draining. Disabled listeners do not block readiness.
- `GET /metrics`: enabled by default; use `-metrics=false` to return HTTP 404.
  Health and readiness remain available with metrics disabled.

Known enabled endpoints accept GET only; other methods return 405 with
`Allow: GET` (including HEAD). Unknown paths and disabled metrics return 404.
Probe/error bodies are plain text, not native API problem JSON.

## Readiness dependencies

`internal/obs.Checker` is a seam for future store-connectivity checks. A configured
checker must succeed for every readiness request after startup; failures return
503 without exposing error details. The daemon currently supplies no checker:
readiness does **not** claim external database or downstream-device connectivity.

## Prometheus exposition

The content type is `text/plain; version=0.0.4; charset=utf-8`.
`lwm2m_registrations` is a gauge with HELP and TYPE metadata, computed on every
scrape as `len(srv.Store().All())`. It counts current stored registrations, not
historical registration events or independently verified reachable devices.
Re-registration replaces the registration rather than incrementing the count;
deregistration removes it. Store expiry semantics determine expiry visibility.

`lwm2m_registration_events_total{kind}` counts successful lifecycle events.
`kind` is `register`, `update`, `deregister`, or `expired`. Re-registration
counts as `register`; client and operator removal count as `deregister`.
Expiry counts separately. The metric has no device or tenant labels.

`lwm2m_operations_total{type,status}` counts committed terminal operation
transitions. The labels use the operation types and terminal statuses in
[API.md](API.md) §6.3 and §6.1. Failed conditional transitions do not count.
`lwm2m_operation_duration_seconds{kind,status}` is a histogram observed once
per committed terminal transition, from operation creation to that transition.
It uses the same bounded operation types and terminal statuses as the counter.
The cumulative bucket boundaries in seconds are 0.005, 0.01, 0.025, 0.05,
0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, and +Inf. Negative durations caused by
clock skew are recorded as zero.

`lwm2m_webhook_deliveries_total{result}` counts each delivery attempt, including
retries and test deliveries. `result` is `success` for a 2xx response and
`failure` otherwise. Neither metric contains device or tenant labels.

`lwm2m_coap_udp_refused_total{reason}` counts messages that got no answer on
`-udp-transport lean`. For a dropped request the device sends it again, and that
is handled as new. The reasons are `peer_queue` (16 messages of one address
wait), `name_queue` (4 Registers for one endpoint name wait, or 4 Updates and
De-registers for one location), `queue` (all places for that kind of traffic are
taken), `memory` (no room to remember the message), `peers` (`max-unregistered-peers`
is reached and no peer can be dropped), `reply_dropped` (a repeated message whose
reply is no longer kept; it was handled before) and `notification` (not supported
yet).

`lwm2m_async_inflight` is a gauge of accepted `server.Async` requests that
have not returned, including requests waiting for a sleeping device.
`lwm2m_async_rejections_total` counts calls rejected with `ErrAsyncFull`.
Both are scoped to the daemon's server, have no labels, and reset on restart.

These counters are process-local and reset when the daemon restarts. Only
observed label combinations are emitted; metadata remains visible before the
first event. Scrapes may observe a committed operation immediately before its
counter increment. A handler without a count callback emits no registration
series.
