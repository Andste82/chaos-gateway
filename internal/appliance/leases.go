package appliance

import (
	"fmt"
	"strconv"
	"strings"
)

// KeaLeaseFiles is a shell command that prints Kea's DHCPv4 lease files of an installed gateway in the order Kea loads them (the
// files the lease file cleanup leaves, then the current one), so that the last line of an address is its lease. The Kea container
// keeps them below /var/lib/chaosgw/kea (its /var/lib/kea).
const KeaLeaseFiles = "sudo sh -c 'cd /var/lib/chaosgw/kea && for f in kea-leases4.csv.2 kea-leases4.csv.1 kea-leases4.csv.completed kea-leases4.csv; do if [ -f $f ]; then cat $f; fi; done'"

// KeaLease is one lease as Kea's memfile keeps it: what a lease that survived an update unchanged must still have. Kea writes a
// renewal as a new line with a later expiry, so equal values mean the lease is the one from before and was not given again.
type KeaLease struct {
	Address, HWAddr, Hostname string
	ValidLifetime, Expire     int64
}

// ParseKeaLeases reads the lines of Kea's memfile lease files (one or more files, each starting with its header) and returns the
// lease of each address: the last line that names it, as Kea does when it loads the files.
func ParseKeaLeases(text string) (map[string]KeaLease, error) {
	leases := map[string]KeaLease{}
	var col map[string]int
	for n, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		f := strings.Split(line, ",")
		if f[0] == "address" {
			col = map[string]int{}
			for i, name := range f {
				col[name] = i
			}
			for _, need := range []string{"hwaddr", "valid_lifetime", "expire", "hostname"} {
				if _, ok := col[need]; !ok {
					return nil, fmt.Errorf("appliance: line %d: the header of the lease file has no column %s: %s", n+1, need, line)
				}
			}
			continue
		}
		if col == nil {
			return nil, fmt.Errorf("appliance: line %d: a lease before the header of the lease file: %s", n+1, line)
		}
		if len(f) < len(col) {
			return nil, fmt.Errorf("appliance: line %d: %d fields, the header has %d: %s", n+1, len(f), len(col), line)
		}
		valid, err1 := strconv.ParseInt(f[col["valid_lifetime"]], 10, 64)
		expire, err2 := strconv.ParseInt(f[col["expire"]], 10, 64)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("appliance: line %d: the lifetime or the expiry is no number: %s", n+1, line)
		}
		leases[f[0]] = KeaLease{Address: f[0], HWAddr: f[col["hwaddr"]], Hostname: f[col["hostname"]], ValidLifetime: valid, Expire: expire}
	}
	return leases, nil
}
