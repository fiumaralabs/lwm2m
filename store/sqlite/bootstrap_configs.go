package sqlite

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/fiumaralabs/lwm2m/bootstrap"
)

// Leshan configs use a separate namespace because their JSON format and secret
// redaction differ from native API configs. '/' is invalid in a tenant ID.
const leshanConfigTenant = "/leshan-bootstrap"

type BootstrapConfigs struct{ devices *Devices }

func (s *Devices) BootstrapConfigs() *BootstrapConfigs { return &BootstrapConfigs{devices: s} }

func (s *BootstrapConfigs) Put(ep string, c *bootstrap.BootstrapConfig) error {
	if strings.TrimSpace(ep) == "" {
		return fmt.Errorf("%w: empty endpoint", bootstrap.ErrInvalidConfig)
	}
	if err := c.Validate(); err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return s.devices.PutBootstrapConfig(context.Background(), leshanConfigTenant, ep, b)
}

// The ConfigStore interface cannot return errors on Get or Delete; do not
// silently interpret database failures or corrupt data as missing configs.
func (s *BootstrapConfigs) Get(ep string) (*bootstrap.BootstrapConfig, bool) {
	b, ok, err := s.devices.GetBootstrapConfig(context.Background(), leshanConfigTenant, ep)
	if err != nil {
		panic(fmt.Errorf("bootstrap config get: %w", err))
	}
	if !ok {
		return nil, false
	}
	var c bootstrap.BootstrapConfig
	if err := json.Unmarshal(b, &c); err != nil {
		panic(fmt.Errorf("bootstrap config decode: %w", err))
	}
	return &c, true
}

func (s *BootstrapConfigs) Delete(ep string) bool {
	ok, err := s.devices.DeleteBootstrapConfig(context.Background(), leshanConfigTenant, ep)
	if err != nil {
		panic(fmt.Errorf("bootstrap config delete: %w", err))
	}
	return ok
}
