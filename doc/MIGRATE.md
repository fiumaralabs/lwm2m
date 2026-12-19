# Move an `lwm2md` installation

This procedure moves a single SQLite-backed installation to another host or
path. Try it on a disposable copy first. It is not a high-availability or
zero-downtime procedure. For backup, restore and rollback details see
[Self-hosting](SELF-HOSTING.md). Use a compatible daemon revision and retain the
old binary, database and configuration for rollback.

## Prepare the copy

1. Inventory the database and external files. Move the JSON config, the API key
   file, the server certificate and private key when configured, and the
   `fw-dir` contents when used. Include any other files referenced by your
   configuration, such as a local JWKS. These files are not included in the
   SQLite snapshot. See [configuration](config.md) and
   [Self-hosting: Back up](SELF-HOSTING.md#back-up).
2. Restrict access to the snapshot and external files. The database can contain
   device credentials; the private key and API key file also need protection.
   Transfer them over a secure channel to a private directory on the target.
3. While the source daemon is running, create a new snapshot:

   ```sh
   lwm2md backup -store /old/path/store.db -out /private/new-backup.db
   ```

   The destination must not exist. This is a point-in-time snapshot. Writes
   accepted after it are not included. Plan a maintenance window, stop writers
   and take a final fresh snapshot before switching traffic; otherwise reconcile
   later writes yourself. Do not have two active installations serving the same
   devices during cutover.
4. On the target, with no process using the destination database, copy the
   snapshot to the new store path. Do not copy stale `-wal` or `-shm` sidecars
   alongside it. Keep the snapshot unchanged for recovery. See
   [Self-hosting: Restore](SELF-HOSTING.md#restore).

## Configure and switch

1. Update `store`, `api-keys`, certificate, key and `fw-dir` paths in the copied
   configuration as needed. Update HTTP, CoAP, CoAPS, bootstrap and firmware
   listener addresses for the target. Set `advertise-coap` and
   `advertise-coaps` to device-reachable URIs, including mapped ports. Configure
   firmware advertised origins if used. Bind addresses are not automatically
   advertised as device-facing server URIs. See [configuration](config.md) and
   [firmware API](API.md#111-artifacts).
2. Start the compatible binary with `-config` and, if registrations are to
   persist, `-registration-store=sqlite` as described in
   [Self-hosting](SELF-HOSTING.md#build-and-configure). Check `/readyz` and
   authenticate to `/v1/info`; confirm the advertised URIs match the target.
   Verify the devices, credentials metadata, operations and event history you
   need before directing devices or clients to the target.
3. Update device or bootstrap configuration, routing and DNS as applicable.
   A restored database retains its device security information; the snapshot
   does not itself change device-side credentials or server addresses. Devices
   must reach the new address and may need to re-register. Plan for this and
   test your device-specific provisioning and reconnection procedure. No
   physical-device migration is demonstrated here.
4. Keep the old installation stopped and its files intact until verification is
   complete. For rollback, stop the target and restore the old snapshot and
   matching files as described in [Self-hosting](SELF-HOSTING.md#update-and-rollback).
   Changes accepted after the snapshot are not in that backup.

`TestMigrateInstallation` in `cmd/lwm2md/migrate_test.go` takes an online
snapshot, starts another daemon from a different directory and listener
addresses, and checks authenticated `/v1` access to the restored device,
credential identity, operation and event plus the new advertised URIs. It uses
synthetic data and does not prove a real device can reconnect or that external
files other than the API key file were copied correctly.

## Export to another provider

The API can export selected readable records, not a complete restorable database.
Use an appropriately scoped key over HTTPS, follow `nextCursor` until absent,
restrict the resulting files and consult [API conventions](API.md#2-conventions)
for pagination and errors. Start with `GET /v1/devices`; for each endpoint,
retrieve its operations and paged events using `/v1/devices/{ep}/operations`
and `/v1/devices/{ep}/events`. Other resources, including firmware and jobs,
are listed in [API resources](API.md#4-resources-at-a-glance). Firmware content
can be downloaded from `/v1/firmware/{id}/content`; see
[firmware](API.md#111-artifacts). API event history is subject to retention;
`/v1/events` is an SSE stream, not a finite JSON list.

Credential secrets are write-only, and API key tokens are returned only at
creation. Their list or GET endpoints cannot recover those secrets. Obtain
credentials from your own secure records or provision replacements on the new
provider. Import formats, identifiers, retained history and device cutover
behavior depend on that provider. The API does not provide a one-command
cross-provider import. See [credentials](API.md#91-device-credentials),
[events](API.md#16-events) and [API keys](API.md#172-api-keys).
