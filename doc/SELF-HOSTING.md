# Self-hosting `lwm2md`

This guide covers a single daemon using SQLite or PostgreSQL. It is not a
production readiness or high-availability claim. Test procedures on a disposable
copy before relying on them.

## Build and configure

From a checkout of the desired revision, build with:

```sh
go build -o lwm2md ./cmd/lwm2md
./lwm2md -h
```

Configure listeners, API keys and the store as described in [config.md](config.md).
Use `-store=sqlite:/path/to/store.db -registration-store=sqlite` to persist
registrations as well as the device store. The default registration store is
in memory. Configure and protect the API key file separately; it is not part
of the SQLite backup. The daemon process tests in `cmd/lwm2md/backup_test.go`
exercise the build and these SQLite flags. The configuration parser is tested
in `cmd/lwm2md/config_test.go`.

## PostgreSQL

The following SQLite backup and rollback sections do not apply to PostgreSQL.
To use PostgreSQL, supply a password-free connection string and a PostgreSQL
password file readable only by the daemon user. For example, with an existing
password file in the standard `.pgpass` format:

```sh
export PGPASSFILE=/path/to/private/pgpass
./lwm2md -store='postgres:host=localhost port=5432 dbname=lwm2m user=lwm2m sslmode=verify-full'
```

Adjust the host, database, user, TLS settings, and password file for your server.
On Unix, restrict the password file to owner access (`chmod 0600`). The pgx driver
reads `PGPASSFILE`; do not put passwords in the DSN, shell history, or command
line. Protect the file and the database connection. See the PostgreSQL
[password file documentation](https://www.postgresql.org/docs/current/libpq-pgpass.html).

On startup, the daemon applies pending embedded SQL migrations from
`store/postgres` in a transaction. It records applied filenames in
`schema_migrations` and uses an advisory transaction lock to serialize concurrent
migrators. The database user needs permission to create and modify the schema.
Back up before upgrading; do not assume an older daemon can use a migrated schema.

With `-store=postgres:<dsn>`, the daemon uses PostgreSQL stores for devices,
security information, API keys, operations, events, observations, webhooks and
delivery history, settings, and state. Time-series data uses PostgreSQL when
it is enabled (`cmd/lwm2md/main.go`). `TestPostgresDaemonRestart` checks device
and operation persistence (`cmd/lwm2md/postgres_restart_test.go`).

The daemon also wires PostgreSQL bootstrap credentials, sessions and configs,
OSCORE credentials and transport, and firmware (`cmd/lwm2md/main.go`).
`TestPostgresAdditionalStoresRestart` checks these stores across a restart and
exercises bootstrap, firmware content delivery, and OSCORE registration after
restart (`cmd/lwm2md/postgres_stores_restart_test.go`).

Jobs, firmware updates, models, device profiles, EST configs, trust anchors,
and audit use PostgreSQL stores (`cmd/lwm2md/main.go`).
`TestPostgresRemainingStoresRestart` checks jobs, models, device profiles, EST
configs, trust anchors, and audit across a restart
(`cmd/lwm2md/postgres_remaining_restart_test.go`).

The following limits apply:

- Registrations default to memory. Add `-registration-store=postgres` alongside
  `-store=postgres:<dsn>` to persist them (`cmd/lwm2md/main.go`,
  `cmd/lwm2md/postgres_registration_restart_test.go`).
- Admission requires `-registration-store=postgres` as well, so the registration
  and its admission commit together. Run one daemon per database: a starting
  daemon treats any open receipt run as an unclean shutdown
  (`cmd/lwm2md/admission_postgres_test.go`).
- By default the daemon opens at most 20 connections, and 10 more with
  admission. When PostgreSQL does not answer within `-postgres-call-timeout`
  (10 s), the call fails and the client has to retry; the daemon reconnects by
  itself. See [PostgreSQL connections](config.md#postgresql-connections).
- `lwm2md backup` accepts a SQLite database path, not a PostgreSQL DSN
  (`cmd/lwm2md/backup.go`).

For PostgreSQL backup and restore, use PostgreSQL's standard tools. For example,
configure `PGSSLMODE` and any required TLS settings for the tools, and add a
password-file entry for the recovery database. With an existing empty recovery
database, set `SOURCE_DSN` and `RESTORE_DSN` to password-free PostgreSQL
connection strings for the source and recovery databases. Use `pg_dump` and
`pg_restore` from the same PostgreSQL major version as both servers: newer
clients can emit settings that an older recovery server rejects:

```sh
pg_dump -Fc -f /safe/private/lwm2m.dump "$SOURCE_DSN"
pg_restore --exit-on-error -d "$RESTORE_DSN" /safe/private/lwm2m.dump
```

Restrict access to the dump because it can contain credentials. Protect and back
up the daemon configuration, API key file, and other external files separately.
Stop the daemon before restoring into its database. Retain the old database and
verify the restored records before resuming service. A restore discards writes
made after the backup; rehearse recovery on a disposable database first.
`TestPostgresBackupRestoreDrill` in
`cmd/lwm2md/postgres_backup_drill_test.go` runs these commands against disposable
databases and checks restored devices, operations, events, and API-key access.
It requires `LWM2M_POSTGRES_TEST_DSN`, permission to create and drop databases,
and `pg_dump` and `pg_restore` in PATH. It skips if either tool's major version
differs from the test server's.

`TestPostgresDaemonRestart` in `cmd/lwm2md/postgres_restart_test.go` checks that a
device and an operation survive a daemon restart. It skips unless
`LWM2M_POSTGRES_TEST_DSN` is set to a test database DSN.
`TestPostgresRegistrationDaemonRestart` in
`cmd/lwm2md/postgres_registration_restart_test.go` checks registration persistence
across a daemon restart with the same test database requirement. Neither test
checks the backup procedure.

## SQLite backup

While the daemon is running:

```sh
./lwm2md backup -store /path/to/store.db -out /safe/private/new-backup.db
```

`-store` here is a filesystem path, not the `sqlite:` flag value. The command
uses a SQLite snapshot, including committed changes in the WAL, and refuses an
existing destination, including an empty file. It fails rather than creating a
missing source. Use a trusted private destination directory. The file is
created with owner-only permissions and can contain device credentials and
other sensitive data. Protect and separately back up configuration, API key
files, and any other external files; they are not included in this snapshot.

`TestOnlineBackupRestore` exercises a backup while the daemon runs, rejects an
existing destination, and checks a restored registration, security information,
operation and event. `TestBackupRejectsMissingSourceAndExistingEmptyFile` tests
missing source and empty destination handling.

## Restore

1. Stop the daemon and ensure no process has the target database open. Retain
   the old database and its `-wal` and `-shm` files together in a secure place
   for recovery. Do not mix sidecars from the old database with the restored
   database.
2. Copy the backup to the configured database path, with permissions appropriate
   to the daemon user. Restore the matching configuration and external key files
   separately. Keep the original backup unchanged.
3. Start the daemon with the SQLite and registration-store settings above. Check
   `/readyz` and verify the records important to your installation.

The daemon checks SQLite `user_version` on startup and rejects versions newer
than it supports. Older schemas can be migrated on startup. `TestDaemonRejectsNewerSchema`
checks rejection. `TestOnlineBackupRestore` starts a fresh daemon on the backup
and checks the restored records. The test does not cover external configuration
or key files.

## Update and rollback

Before updating, take and securely retain a backup and the matching configuration
and external files. Build the new revision as above, stop the daemon, retain the
old binary, then start the new binary against the store. Check `/readyz` and the
records you depend on. Startup can migrate the database.

For rollback, stop the daemon and restore the pre-update backup, matching
configuration and external files before starting the retained old binary. Do
not assume an old binary can read a database migrated by a newer binary. Writes
made after the backup will not be present after rollback.

`TestSQLiteUpgradeRollbackDrill` exercises three SQLite schema upgrades and
backup restores. The version-1 fixture contains a device. The version-6 fixture
contains a device, credential, operation, event and API key. The third starts
with an empty schema generated by the store migrator at revision `a71a8e49`,
before migration 043 and later unnumbered additions, then seeds those records
and a registration. Each checks daemon readiness, native API reads, migrated
rows, and restored pre-update rows and schema. Migration 031 added
registrations without changing `user_version` from 23, so the test checks
table presence as well as the version. It does not run an old daemon binary,
restore external configuration or key files, or test recovery of writes made
after the backup. Rehearse the full procedure for your own installation.
