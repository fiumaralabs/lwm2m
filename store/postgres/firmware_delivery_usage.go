package postgres

import (
	"fmt"

	"github.com/fiumaralabs/lwm2m/apiv1"
)

var _ apiv1.FirmwareDeliveryStore = (*Firmware)(nil)

func (s *Firmware) DeleteFirmwareDelivery(tenant string) {
	if _, err := s.db.Exec(`DELETE FROM firmware_delivery_usage WHERE tenant=$1`, tenant); err != nil {
		panic(fmt.Errorf("firmware delivery usage: %w", err))
	}
}

func (s *Firmware) AddFirmwareDelivery(tenant, day string, bytes int64) {
	_, err := s.db.Exec(`INSERT INTO firmware_delivery_usage(tenant,day,bytes) VALUES($1,$2,$3) ON CONFLICT(tenant,day) DO UPDATE SET bytes=firmware_delivery_usage.bytes+excluded.bytes`, tenant, day, bytes)
	if err != nil {
		panic(fmt.Errorf("firmware delivery usage: %w", err))
	}
}

func (s *Firmware) FirmwareDelivery(tenant string) map[string]int64 {
	rows, err := s.db.Query(`SELECT day, bytes FROM firmware_delivery_usage WHERE tenant=$1`, tenant)
	if err != nil {
		panic(fmt.Errorf("firmware delivery usage: %w", err))
	}
	defer rows.Close()
	result := map[string]int64{}
	for rows.Next() {
		var day string
		var bytes int64
		if err := rows.Scan(&day, &bytes); err != nil {
			panic(fmt.Errorf("firmware delivery usage: %w", err))
		}
		result[day] = bytes
	}
	if err := rows.Err(); err != nil {
		panic(fmt.Errorf("firmware delivery usage: %w", err))
	}
	return result
}
