package executor

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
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
// (the entry keeps the one it has, and none is created); an entry that is gone or has no MAC address is not an error but
// reported as not asked, anything else is an error. The probe makes no new generation.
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
	answering := func(stderr string) Runner {
		return &fakeRunner{respond: func(c Command) (Result, error) {
			if c.Tool == ToolIP && stderr != "" {
				return Result{Exit: 1, Stderr: stderr}, nil
			}
			return Result{}, nil
		}}
	}
	missed := func(t *testing.T, out Outcome) []int {
		t.Helper()
		if len(out.Data) != 1 {
			t.Fatalf("data: %s", out.Data)
		}
		var r NeighProbeResult
		if err := json.Unmarshal(out.Data[0], &r); err != nil {
			t.Fatal(err)
		}
		return r.Missed
	}
	if out, err := assigned(answering("")).Do(context.Background(), op); err != nil || missed(t, out) != nil {
		t.Errorf("all entries asked: %v, %v", err, out.Data)
	}
	// an entry that is gone (the garbage collector removed it), or one without a MAC address (FAILED or INCOMPLETE: the
	// kernel resolved it on its own and got no answer), was not asked, and the result says which
	for stderr, want := range map[string][]int{
		"RTNETLINK answers: No such file or directory\nCommand failed -:1\n":                                                          {0},
		"Error: No link layer address given.\nCommand failed -:2\n":                                                                   {1},
		"Error: No link layer address given.\nCommand failed -:1\nRTNETLINK answers: No such file or directory\nCommand failed -:2\n": {0, 1},
	} {
		out, err := assigned(answering(stderr)).Do(context.Background(), op)
		if err != nil {
			t.Errorf("%q is an error: %v", stderr, err)
			continue
		}
		if got := missed(t, out); !slices.Equal(got, want) {
			t.Errorf("%q: missed %v, want %v", stderr, got, want)
		}
	}
	for _, stderr := range []string{
		"RTNETLINK answers: Operation not permitted\nCommand failed -:1\n",                                                                   // refused
		"RTNETLINK answers: No such file or directory\nCommand failed -:1\nRTNETLINK answers: Operation not permitted\nCommand failed -:2\n", // one refused among benign ones
		"Cannot open network namespace \"gw\": No such file or directory\n",                                                                  // no line: nothing ran
		"Error: No link layer address given.\nCommand failed -:3\n",                                                                          // a line the request does not have
		"No such file or directory\nInvalid argument\nCommand failed -:1\n",                                                                  // two answers for one line
	} {
		if _, err := assigned(answering(stderr)).Do(context.Background(), op); err == nil {
			t.Errorf("%q is not an error", stderr)
		}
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
