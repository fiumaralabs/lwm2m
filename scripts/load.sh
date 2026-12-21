#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
go test -tags load -run '^TestLoad(SQLiteRegistrations)?$' -v ./transport/coap -count=1 -timeout 30m
