package ctl

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Andste82/chaos-gateway/internal/model"
)

// The devices (#166): `chaosctl device show` prints a device as the gateway sees it, with its name in the gateway's DNS,
// and `device set --dns-name` gives a configured device a DNS label of its own or takes it away again. The device is
// named the way the device pages and `wait device` name it: GET /devices/{ref} takes a UUID or a name, so chaosctl has
// no resolver of its own. Setting the label is a change of the configuration, not an overlay, so it makes a revision
// from a merge patch and applies it, as `probe add` does; that needs a token with the scope full (show needs read).

// getDevice is the device the gateway finds under ref (a UUID or a name), or an error that ends the command: a device
// the gateway does not know is 2 with its explanation.
func (a *app) getDevice(ctx context.Context, cl *client, ref string) (model.DeviceView, error) {
	var dv model.DeviceView
	if _, err := cl.call(ctx, http.MethodGet, "/devices/"+url.PathEscape(ref), nil, nil, &dv); err != nil {
		return model.DeviceView{}, apiFail(err)
	}
	return dv, nil
}

// networkNames is the networks by id; a gateway that cannot be asked gives none, and the ids are shown instead.
func networkNames(ctx context.Context, cl *client) map[string]string {
	names := map[string]string{}
	nets, err := listAll[struct {
		Id     string `json:"id"`
		Config struct {
			Name string `json:"name"`
		} `json:"config"`
	}](ctx, cl, "/networks", nil)
	if err != nil {
		return names
	}
	for _, n := range nets {
		names[n.Id] = n.Config.Name
	}
	return names
}

// deviceName is the name of the device with this id, or the id when the gateway does not say.
func (a *app) deviceName(ctx context.Context, cl *client, id string) string {
	var dv model.DeviceView
	if _, err := cl.call(ctx, http.MethodGet, "/devices/"+url.PathEscape(id), nil, nil, &dv); err != nil || dv.Name == "" {
		return id
	}
	return dv.Name
}

// dnsLine says in words what the gateway's DNS answers for the device's name: `<fqdn> -> <address>` while it resolves,
// else why it does not. takenBy names the device that holds the name instead.
func dnsLine(d *model.DeviceDns, takenBy func(string) string) string {
	if d == nil {
		return "-"
	}
	fqdn := printable(deref(d.Fqdn))
	switch d.Status {
	case model.Resolves:
		return fmt.Sprintf("%s -> %s", fqdn, deref(d.Address))
	case model.NoDomain:
		if d.Network == nil {
			return "no name: the device has no network (none is configured, and it is not seen in one)"
		}
		return "no name: the device's network has no DNS domain (dns.domain)"
	case model.NoLabel:
		return "no name: the device's name gives no DNS label; set one with --dns-name"
	case model.NoAddress:
		return fqdn + " is NXDOMAIN: the device has no fixed IP and no address the gateway sees"
	case model.OutsideNetwork:
		return fqdn + " is NXDOMAIN: the device is seen only at addresses outside its network"
	case model.Taken:
		if d.TakenBy == nil {
			return fqdn + " is the gateway's own name; set another --dns-name"
		}
		return fmt.Sprintf("%s is taken by the device %s; set another --dns-name", fqdn, printable(takenBy(d.TakenBy.String())))
	case model.Shadowed:
		return fqdn + " is answered by a static DNS entry of the same name, not with the device's address"
	}
	return fmt.Sprintf("%s (%s)", fqdn, d.Status)
}

// printDevice prints a device line by line, the values in one column.
func printDevice(w io.Writer, dv *model.DeviceView, networks map[string]string, takenBy func(string) string) {
	netName := func(id string) string {
		if n := networks[id]; n != "" {
			return printable(n)
		}
		return id
	}
	network := "-"
	if dv.Network != nil {
		network = netName(dv.Network.String())
	}
	addresses := "-"
	if dv.Observed.Addresses != nil && len(*dv.Observed.Addresses) > 0 {
		addresses = strings.Join(*dv.Observed.Addresses, ", ")
	}
	online := "no"
	if dv.Observed.Online {
		online = "yes"
	}
	fmt.Fprintf(w, "name:       %s\nid:         %s\norigin:     %s\nnetwork:    %s\naddresses:  %s\nonline:     %s\n",
		printable(dv.Name), dv.Id, dv.Origin, network, addresses, online)
	if d := dv.Dns; d != nil {
		label := "-"
		if d.Name != nil {
			label = printable(*d.Name)
			if d.Derived {
				label += " (derived from the name)"
			} else {
				label += " (dns_name)"
			}
		}
		// the network whose domain applies is the configured one, else the one the device is seen in
		if d.Network != nil && (dv.Network == nil || *d.Network != *dv.Network) {
			label += ", in the network " + netName(d.Network.String())
		}
		fmt.Fprintf(w, "dns label:  %s\n", label)
	}
	line := dnsLine(dv.Dns, takenBy)
	if dv.Dns == nil {
		switch dv.Origin {
		case model.DeviceOriginDiscovered:
			line = "- (a discovered device has no DNS name; adopt it first)"
		case model.DeviceOriginProbe:
			line = "- (a probe has no DNS name)"
		}
	}
	fmt.Fprintf(w, "dns:        %s\n", line)
}

func (a *app) deviceCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "device", Short: "The devices: what the gateway sees and their DNS names"}

	show := &cobra.Command{
		Use:   "show <name|id>",
		Short: "Print a device with its addresses and its DNS name",
		Long: `Prints a device as the gateway sees it now: its name, where it comes from (configured, discovered, a WireGuard client
or a probe), its network, the addresses it is seen at, whether it is online, and its name in the gateway's DNS: the
name and the address the DNS proxy answers for it, or why the name does not resolve. The device is named by its name
(ignoring case) or its UUID, as in the web UI; a discovered device by its UUID. It needs a token with the scope read.

The DNS name of a configured device is <label>.<domain>: the label is its dns_name, else derived from its name (lower
case, every other character a '-'), and the domain is the dns.domain of its network.`,
		Example: `  chaosctl device show Kamera_Flur_1
  chaosctl device show 3f6c1c52-8a5e-4c5e-9d8a-0b6f1e2a7c11 --json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cl, err := a.client()
			if err != nil {
				return err
			}
			dv, err := a.getDevice(cmd.Context(), cl, args[0])
			if err != nil {
				return err
			}
			if a.asJSON {
				a.printJSON(dv)
				return nil
			}
			ctx := cmd.Context()
			printDevice(a.env.Stdout, &dv, networkNames(ctx, cl), func(id string) string { return a.deviceName(ctx, cl, id) })
			return nil
		},
	}

	var dnsName, message string
	var force bool
	set := &cobra.Command{
		Use:   "set <name|id> --dns-name <label>",
		Short: "Give a configured device a DNS name of its own",
		Long: `Changes a configured device and applies the change: --dns-name sets the label of its name in the gateway's DNS
(<label>.<domain of its network>), one DNS label in lower case: a-z, 0-9 and '-' (not first or last), at most 63
characters. --dns-name "" removes it, and the label is derived from the device's name again. The gateway refuses a
label that another device of the same domain has, and the label gw, which is the gateway's own name.

The change goes into a new revision that is applied at once, as the web UI does after its preview; it needs a token with
the scope full. A discovered device has no configuration to change (adopt it first), and the name of a WireGuard client
follows its name. The DNS proxy answers the new name a moment after the apply.`,
		Example: `  chaosctl device set Kamera_Flur_1 --dns-name cam
  chaosctl device set Kamera_Flur_1 --dns-name ""`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// an empty flag removes the label, an absent one changes nothing: a set without a change sends nothing
			if !cmd.Flags().Changed("dns-name") {
				return failf(ExitError, "nothing to change: name what to set, --dns-name <label> (--dns-name \"\" removes it)")
			}
			cl, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			dv, err := a.getDevice(ctx, cl, args[0])
			if err != nil {
				return err
			}
			switch dv.Origin {
			case model.DeviceOriginConfigured:
			case model.DeviceOriginDiscovered:
				return failf(ExitError, "%s is a discovered device and has no configuration to change: adopt it first (in the web UI or with the API)", printable(dv.Name))
			case model.DeviceOriginWireguardClient:
				return failf(ExitError, "%s is a WireGuard client: its DNS name follows its name", printable(dv.Name))
			case model.DeviceOriginProbe:
				return failf(ExitError, "%s is a probe: a probe has no DNS name", printable(dv.Name))
			default:
				return failf(ExitError, "%s is a device of the kind %q, which chaosctl cannot change", printable(dv.Name), dv.Origin)
			}
			// a merge patch removes a key with null
			var value any
			what := "chaosctl: remove the DNS name of " + dv.Name
			if dnsName != "" {
				value = dnsName
				what = "chaosctl: set the DNS name of " + dv.Name + " to " + dnsName
			}
			if message != "" {
				what = message
			}
			patch := map[string]any{"devices": map[string]any{dv.Id.String(): map[string]any{"dns_name": value}}}
			res, err := a.applyConfig(ctx, cl, patch, what, force)
			if err != nil {
				return err
			}
			if a.asJSON {
				a.printJSON(map[string]any{"id": dv.Id, "name": dv.Name, "dns_name": value, "revision": res.Revision})
				return nil
			}
			if dnsName != "" {
				fmt.Fprintf(a.env.Stdout, "set the DNS name of %s to %s in revision %d\n", printable(dv.Name), printable(dnsName), res.Revision)
			} else {
				fmt.Fprintf(a.env.Stdout, "removed the DNS name of %s in revision %d; it is derived from the name again\n", printable(dv.Name), res.Revision)
			}
			// what the DNS answers now; a gateway that cannot be asked again leaves it out
			if now, err := a.getDevice(ctx, cl, dv.Id.String()); err == nil {
				fmt.Fprintf(a.env.Stdout, "dns:        %s\n", dnsLine(now.Dns, func(id string) string { return a.deviceName(ctx, cl, id) }))
			}
			return nil
		},
	}
	set.Flags().StringVar(&dnsName, "dns-name", "", `the label of the device's DNS name; "" removes it, so the label is derived from the name`)
	set.Flags().StringVar(&message, "message", "", "the message of the revision (default: what the command changes)")
	set.Flags().BoolVar(&force, "force", false, "also remove the overlays and abort the runs that refer to what the revision deletes")

	cmd.AddCommand(show, set)
	return cmd
}
