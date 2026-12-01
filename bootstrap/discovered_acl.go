package bootstrap

import (
	"fmt"

	"github.com/fiumaralabs/lwm2m"
)

// checkDiscoveredACLs runs before any bootstrap mutation.
func (ss *session) checkDiscoveredACLs() error {
	version := ""
	for _, e := range ss.res.Discover {
		if e.Path.IsRoot() {
			for _, a := range e.Attrs {
				if a.Name == "lwm2m" {
					version, _ = a.Value.(string)
				}
			}
		}
	}
	// LwM2M 1.0 does not support Bootstrap-Read: retain the previous behaviour.
	if version == "1.0" {
		return nil
	}
	if version != "1.1" && version != "1.2" {
		return fmt.Errorf("bootstrap: cannot determine client version for ACL validation (BS-26)")
	}
	accounts := map[uint16]bool{}
	for _, s := range ss.cfg.Security {
		if !s.BootstrapServer && s.ServerID != nil {
			accounts[*s.ServerID] = true
		}
	}
	for _, e := range ss.res.Discover {
		if !e.Path.IsInstance() || e.Path.Object() != 1 {
			continue
		}
		deleted := false
		for _, d := range ss.cfg.ToDelete {
			if e.Path.HasPrefix(lwm2m.MustParsePath(d)) {
				deleted = true
				break
			}
		}
		if deleted {
			continue
		}
		found := false
		for _, a := range e.Attrs {
			if a.Name == "ssid" {
				if n, ok := a.Value.(uint64); ok {
					accounts[uint16(n)] = true
					found = true
				}
			}
		}
		if found {
			continue
		}
		if err := ss.read(e.Path); err != nil {
			return err
		}
		for _, n := range ss.res.Reads[e.Path.String()] {
			if n.Path == e.Path.Append(0) && n.Kind == lwm2m.KindValue && n.Value.Type == lwm2m.TypeInteger && n.Value.Int > 0 && n.Value.Int < 65535 {
				accounts[uint16(n.Value.Int)] = true
				found = true
			}
		}
		if !found {
			return fmt.Errorf("bootstrap: cannot read %s Short Server ID (BS-26)", e.Path)
		}
	}
	for id, acl := range ss.cfg.ACLs {
		if acl.Owner != 65535 && !accounts[acl.Owner] {
			return fmt.Errorf("bootstrap: /2/%d: owner %d has no discovered server account (BS-26)", id, acl.Owner)
		}
		for ssid := range acl.ACLs {
			if ssid != 0 && !accounts[ssid] {
				return fmt.Errorf("bootstrap: /2/%d: ACL for ssid %d has no discovered server account (BS-26)", id, ssid)
			}
		}
	}
	return nil
}
