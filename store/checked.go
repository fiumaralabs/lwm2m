package store

// CheckedOSCORECredentials is optionally implemented by OSCORECredentials
// whose lookups can fail. Without it a failed lookup looks like a device
// without OSCORE.
type CheckedOSCORECredentials interface {
	GetChecked(tenant, endpoint string) (OSCORECredential, bool, error)
}

// GetOSCORECredential is s.Get with the failure of a store that reports it.
func GetOSCORECredential(s OSCORECredentials, tenant, endpoint string) (OSCORECredential, bool, error) {
	if c, ok := s.(CheckedOSCORECredentials); ok {
		return c.GetChecked(tenant, endpoint)
	}
	c, ok := s.Get(tenant, endpoint)
	return c, ok, nil
}

// CheckedWebhookReplay is optionally implemented by Webhooks whose lookups can
// fail. Without it a failed lookup looks like a key that was not used before.
type CheckedWebhookReplay interface {
	ReplayChecked(tenant, targetID, key string) (Webhook, bool, error)
}

// ReplayWebhook is s.Replay with the failure of a store that reports it.
func ReplayWebhook(s Webhooks, tenant, targetID, key string) (Webhook, bool, error) {
	if c, ok := s.(CheckedWebhookReplay); ok {
		return c.ReplayChecked(tenant, targetID, key)
	}
	v, ok := s.Replay(tenant, targetID, key)
	return v, ok, nil
}
