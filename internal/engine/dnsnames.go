package engine

import (
	"strings"

	"github.com/google/uuid"

	"github.com/Andste82/chaos-gateway/internal/domain"
	"github.com/Andste82/chaos-gateway/internal/model"
)

// DeviceDNS returns the DNS name of a configured device or a WireGuard client as the API shows it (`DeviceDns`,
// issue #166): what the DNS proxy answers for it now. ok is false for any other device (a probe, a discovered one) and
// for one the plan does not know.
func (s *Snapshot) DeviceDNS(id string) (*model.DeviceDns, bool) {
	d, ok := s.DNS.Devices[strings.ToLower(id)]
	if !ok {
		return nil, false
	}
	return DeviceDNSView(d), true
}

// DeviceDNSView is a device's DNS name in the terms of the spec (`DeviceDns`). The address stays set for a name that
// another one takes or shadows: it says where the name would point.
func DeviceDNSView(d domain.DeviceDNS) *model.DeviceDns {
	out := &model.DeviceDns{Derived: d.Derived, Status: model.DeviceDnsStatus(d.Status)}
	if d.Label != "" {
		label := d.Label
		out.Name = &label
	}
	if u, err := uuid.Parse(d.Network); err == nil {
		out.Network = &u
	}
	if d.FQDN != "" {
		fqdn := d.FQDN
		out.Fqdn = &fqdn
	}
	if d.Address.IsValid() {
		a := d.Address.String()
		out.Address = &a
	}
	if u, err := uuid.Parse(d.TakenBy); err == nil {
		out.TakenBy = &u
	}
	return out
}
