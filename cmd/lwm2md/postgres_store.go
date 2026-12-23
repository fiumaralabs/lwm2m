package main

import "github.com/fiumaralabs/lwm2m/store/postgres"

type postgresDevices struct {
	*postgres.Devices
	db *postgres.DB
}
