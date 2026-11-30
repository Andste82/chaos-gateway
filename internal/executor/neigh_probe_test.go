package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The operation names neighbors by an interface and an IPv4 host address and nothing else: an entry cannot carry an
// option, a MAC address or a network, and one request cannot ask without bound.
func TestNeighProbeRefusesWhatIsNotANeighbor(t *testing.T) {
	good := NeighProbeEntry{Dev: "br-lan0", Address: "10.10.0.31"}
	for name, mod := range map[string]func(*NeighProbeEntry){
		"an option as the address":   func(e *NeighProbeEntry) { e.Address = "lladdr" },
		"a network":                  func(e *NeighProbeEntry) { e.Address = "10.10.0.0/24" },
		"an IPv6 address":            func(e *NeighProbeEntry) { e.Address = "2001:db8::1" },
		"the unspecified address":    func(e *NeighProbeEntry) { e.Address = "0.0.0.0" },
		"the broadcast address":      func(e *NeighProbeEntry) { e.Address = "255.255.255.255" },
		"a multicast address":        func(e *NeighProbeEntry) { e.Address = "224.0.0.1" },
		"a loopback address":         func(e *NeighProbeEntry) { e.Address = "127.0.0.1" },
		"two words as the address":   func(e *NeighProbeEntry) { e.Address = "10.10.0.31 lladdr 02:00:00:00:00:01" },
		"an option as the interface": func(e *NeighProbeEntry) { e.Dev = "-force" },
		"two words as the interface": func(e *NeighProbeEntry) { e.Dev = "br0 nud" },
		"no interface":               func(e *NeighProbeEntry) { e.Dev = "" },
	} {
		e := good
		mod(&e)
		if err := (NeighProbe{Entries: []NeighProbeEntry{e}}).validate(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := (NeighProbe{}).validate(); err == nil {
		t.Error("an operation without entries was accepted")
	}
	if err := (NeighProbe{Entries: make([]NeighProbeEntry, MaxNeighProbes+1)}).validate(); err == nil {
		t.Error("an operation over the limit was accepted")
	}
	if err := (NeighProbe{Target: Target{NS: "gw;id"}, Entries: []NeighProbeEntry{good}}).validate(); err == nil {
		t.Error("an invalid namespace was accepted")
	}
	if err := (NeighProbe{Entries: []NeighProbeEntry{good}}).validate(); err != nil {
		t.Errorf("a plain entry is refused: %v", err)
	}
	if _, err := Decode([]byte(`{"type":"neigh_probe","entries":[{"dev":"br-lan0","address":"10.10.0.31","lladdr":"02:00:00:00:00:01"}]}`)); err == nil {
		t.Error("an entry with a MAC address was decoded")
	}
}

// One `ip -force -batch` in the namespace of the operation, a `neigh change … nud probe` per entry without a MAC address
// (the entry keeps the one it has, and none is created); an entry that is gone is not an error, anything else is. The
// probe makes no new generation.
func TestNeighProbeChangesTheEntriesToProbeAndToleratesAGoneEntry(t *testing.T) {
	fr := &fakeRunner{}
	e := newExec(t, fr)
	if _, err := e.Do(context.Background(), mustDecode(t, `{"type":"assign_interfaces","devs":["br-lan0","br-iot"]}`)); err != nil {
		t.Fatal(err)
	}
	gen := e.Generation()
	op := &NeighProbe{Target: Target{NS: "gw"}, Entries: []NeighProbeEntry{{Dev: "br-lan0", Address: "10.10.0.31"}, {Dev: "br-iot", Address: "10.20.0.7"}}}
	if _, err := e.Do(context.Background(), op); err != nil {
		t.Fatal(err)
	}
	cmds := fr.commands()
	c := cmds[len(cmds)-1]
	if c.Tool != ToolIP || c.NS != "gw" || strings.Join(c.Args, " ") != "-4 -force -batch -" {
		t.Fatalf("%+v", c)
	}
	if want := "neigh change 10.10.0.31 dev br-lan0 nud probe\nneigh change 10.20.0.7 dev br-iot nud probe\n"; c.Stdin != want {
		t.Errorf("batch:\n%s\nwant:\n%s", c.Stdin, want)
	}
	if g := e.Generation(); g != gen {
		t.Errorf("the probe moved the generation from %d to %d", gen, g)
	}

	assigned := func(r Runner) *Executor {
		e := newExec(t, r)
		if _, err := e.Do(context.Background(), mustDecode(t, `{"type":"assign_interfaces","devs":["br-lan0","br-iot"]}`)); err != nil {
			t.Fatal(err)
		}
		return e
	}
	gone := &fakeRunner{respond: func(c Command) (Result, error) {
		if c.Tool == ToolIP {
			return Result{Exit: 1, Stderr: "RTNETLINK answers: No such file or directory\nCommand failed -:1\n"}, nil
		}
		return Result{}, nil
	}}
	if _, err := assigned(gone).Do(context.Background(), op); err != nil {
		t.Errorf("an entry that is gone is an error: %v", err)
	}
	broken := &fakeRunner{respond: func(c Command) (Result, error) {
		if c.Tool == ToolIP {
			return Result{Exit: 1, Stderr: "RTNETLINK answers: Operation not permitted\nCommand failed -:1\n"}, nil
		}
		return Result{}, nil
	}}
	if _, err := assigned(broken).Do(context.Background(), op); err == nil {
		t.Error("a refused change is not an error")
	}
}

// Only the neighbors of Chaos Gateway's own interfaces: an interface that is not assigned, or one that is assigned only
// as the host's own, is refused before anything runs.
func TestNeighProbeStaysOnAssignedInterfaces(t *testing.T) {
	for name, assign := range map[string]string{
		"an interface that is not assigned": `{"type":"assign_interfaces","devs":["br-lan0"]}`,
		"an OS-owned interface":             `{"type":"assign_interfaces","devs":["br-lan0","eth0"],"os_owned":["eth0"]}`,
	} {
		fr := &fakeRunner{}
		e := newExec(t, fr)
		if _, err := e.Do(context.Background(), mustDecode(t, assign)); err != nil {
			t.Fatal(err)
		}
		before := len(fr.commands())
		_, err := e.Do(context.Background(), &NeighProbe{Entries: []NeighProbeEntry{{Dev: "br-lan0", Address: "10.10.0.31"}, {Dev: "eth0", Address: "192.168.1.1"}}})
		if !errors.Is(err, ErrOutOfScope) {
			t.Errorf("%s: %v", name, err)
		}
		if len(fr.commands()) != before {
			t.Errorf("%s: a command ran: %+v", name, fr.commands()[before:])
		}
	}
}
