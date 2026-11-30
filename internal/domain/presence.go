package domain

import (
	"time"

	"github.com/Andste82/chaos-gateway/internal/model"
)

// The probe interval of a network (plan §2.3, issue #164): how long a device may be quiet before the gateway sends it an
// ARP request. 0 turns the requests off.
const (
	DefaultProbeInterval = 45 * time.Second
	MinProbeInterval     = 10 * time.Second
	MaxProbeInterval     = time.Hour
)

// ProbeInterval is the probe interval of a network: its presence.probe_interval, else the default. A WireGuard network
// has none (0): its clients are online by their handshakes, there is no neighbor entry to ask.
func ProbeInterval(n model.Network) time.Duration {
	if disc, _ := n.Discriminator(); disc != "lan" {
		return 0
	}
	lan, err := n.AsLanNetwork()
	if err != nil {
		return 0
	}
	if lan.Presence == nil || lan.Presence.ProbeInterval == nil {
		return DefaultProbeInterval
	}
	d, ok := parseDuration(*lan.Presence.ProbeInterval)
	if !ok || d < 0 {
		return DefaultProbeInterval
	}
	return d
}

func (v *validator) presence(n *NetInfo) {
	p := n.Lan.Presence
	if p == nil || p.ProbeInterval == nil {
		return
	}
	d, ok := parseDuration(*p.ProbeInterval)
	if !ok || (d != 0 && (d < MinProbeInterval || d > MaxProbeInterval)) {
		v.add(n.Path+"/presence/probe_interval", CodeInvalidDuration, "the probe interval must be 0s (no requests) or %v to %v", MinProbeInterval, MaxProbeInterval)
	}
}
