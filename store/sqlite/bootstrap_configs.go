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

// Get preserves the legacy ConfigStore interface. Call GetWithError when the
// distinction between a missing config and a storage failure matters.
func (s *BootstrapConfigs) Get(ep string) (*bootstrap.BootstrapConfig, bool) {
	c, ok, _ := s.GetWithError(ep)
	return c, ok
}

func (s *BootstrapConfigs) GetWithError(ep string) (*bootstrap.BootstrapConfig, bool, error) {
	b, ok, err := s.devices.GetBootstrapConfig(context.Background(), leshanConfigTenant, ep)
	if err != nil {
		return nil, false, fmt.Errorf("bootstrap config get: %w", err)
	}
	if !ok {
		return nil, false, nil
	}
	var c bootstrap.BootstrapConfig
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, false, fmt.Errorf("bootstrap config decode: %w", err)
	}
	return &c, true, nil
}

func (s *BootstrapConfigs) Delete(ep string) bool {
	ok, err := s.devices.DeleteBootstrapConfig(context.Background(), leshanConfigTenant, ep)
	if err != nil {
		panic(fmt.Errorf("bootstrap config delete: %w", err))
	}
	return ok
}
