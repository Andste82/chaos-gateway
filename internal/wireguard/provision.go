package wireguard

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/Andste82/chaos-gateway/internal/model"
	"github.com/Andste82/chaos-gateway/internal/secrets"
)

// Provision makes sure every WireGuard object of a configuration has the keys it needs and returns
// a copy of the configuration with the public keys filled in (plan §2.2.1): the interface key of
// each network, and for every client or link peer in mode `generated` a key pair (and a preshared
// key when asked for). Private keys go to the secrets store, never into the configuration. Raising
// `key.generation` rotates the key pair. The call is idempotent: a second call changes nothing.
//
// A candidate is provisioned before it is stored, so the revision carries the public keys and no
// secret.
func Provision(cfg *model.Configuration, sec *secrets.Store) (*model.Configuration, error) {
	out, err := clone(cfg)
	if err != nil {
		return nil, err
	}
	if out.Networks == nil {
		return out, nil
	}
	ids := make([]string, 0, len(*out.Networks))
	for id := range *out.Networks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		n := (*out.Networks)[id]
		wg, err := n.AsWireGuardNetwork()
		if err != nil || wg.Type != model.WireGuardNetworkTypeWireguard {
			continue
		}
		if sec == nil {
			return nil, errors.New("wireguard: the configuration has WireGuard networks but no secrets store was given")
		}
		if err := ensureInterfaceKey(sec, id); err != nil {
			return nil, err
		}
		switch wg.Kind {
		case model.Hub:
			if wg.Clients != nil {
				clients := *wg.Clients
				for cid, c := range clients {
					key, err := ensurePeerKey(sec, cid, c.Key)
					if err != nil {
						return nil, fmt.Errorf("client %q: %w", c.Name, err)
					}
					c.Key = key
					clients[cid] = c
				}
			}
		case model.Link:
			if wg.Peer != nil {
				key, err := ensurePeerKey(sec, LinkPeerKeyID(id), wg.Peer.Key)
				if err != nil {
					return nil, fmt.Errorf("link %q: %w", wg.Name, err)
				}
				wg.Peer.Key = key
			}
		}
		if err := n.FromWireGuardNetwork(wg); err != nil {
			return nil, err
		}
		(*out.Networks)[id] = n
	}
	return out, nil
}

func generationOf(ks *model.WireGuardKeySettings) int {
	if ks == nil || ks.Generation == nil {
		return 0
	}
	return *ks.Generation
}

func clone(cfg *model.Configuration) (*model.Configuration, error) {
	b, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	var out model.Configuration
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ensureInterfaceKey creates the private key of a network's interface when it has none.
func ensureInterfaceKey(sec *secrets.Store, id string) error {
	k, err := sec.WireGuard(id)
	if err == nil && k.PrivateKey != "" {
		return nil
	}
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return err
	}
	priv, err := GeneratePrivateKey()
	if err != nil {
		return err
	}
	return sec.PutWireGuard(id, secrets.WireGuardKeys{PrivateKey: priv})
}

// ensurePeerKey applies the key settings of a peer: generated keys are created, rotated and
// recorded; provided keys are left alone. It returns the settings with the public key filled in.
func ensurePeerKey(sec *secrets.Store, id string, ks *model.WireGuardKeySettings) (*model.WireGuardKeySettings, error) {
	if ks == nil {
		ks = &model.WireGuardKeySettings{}
	}
	mode := model.Generated
	if ks.Mode != nil {
		mode = *ks.Mode
	}
	ks.Mode = &mode
	wantPSK := ks.PresharedKey != nil && *ks.PresharedKey
	if mode == model.Provided {
		if ks.PublicKey == nil || !ValidKey(*ks.PublicKey) {
			return nil, errors.New("a provided key needs a valid public key")
		}
		// the peer keeps its own key pair, but a preshared key is shared: the gateway generates it
		// and the export tells the administrator
		id = KeyID(id, generationOf(ks))
		rec, err := sec.WireGuard(id)
		if err != nil && !errors.Is(err, secrets.ErrNotFound) {
			return nil, err
		}
		switch {
		case wantPSK && rec.PresharedKey == "":
			if rec.PresharedKey, err = GeneratePresharedKey(); err != nil {
				return nil, err
			}
			if err := sec.PutWireGuard(id, rec); err != nil {
				return nil, err
			}
		}
		return ks, nil
	}
	gen := 0
	if ks.Generation != nil {
		gen = *ks.Generation
	}
	// every generation has a record of its own: raising the generation adds one and leaves the
	// keys of the active revision where they are
	id = KeyID(id, gen)
	rec, err := sec.WireGuard(id)
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return nil, err
	}
	exists := err == nil
	needPair := !exists
	if needPair {
		priv, err := GeneratePrivateKey()
		if err != nil {
			return nil, err
		}
		rec = secrets.WireGuardKeys{PrivateKey: priv, Generation: gen}
	}
	// switching the preshared key off only stops referring to it: the active revision may still
	// use it, and Prune removes it with the generation it belongs to
	if wantPSK && rec.PresharedKey == "" {
		if rec.PresharedKey, err = GeneratePresharedKey(); err != nil {
			return nil, err
		}
		needPair = true
	}
	if needPair {
		if err := sec.PutWireGuard(id, rec); err != nil {
			return nil, err
		}
	}
	// the public key of an exported-once key outlives its private key: it stays as the revision has it
	if rec.PrivateKey != "" {
		pub, err := PublicKey(rec.PrivateKey)
		if err != nil {
			return nil, err
		}
		ks.PublicKey = &pub
	} else if ks.PublicKey == nil {
		return nil, errors.New("the private key was deleted after its export and the configuration has no public key: rotate the key")
	}
	return ks, nil
}

// InterfaceKeys returns the public key of every WireGuard network's interface, derived from the
// private keys in the store; networks without a usable key are left out and the first problem is
// returned with the keys that exist. The compiler needs them for verify and for the exports; they are not
// secret.
func InterfaceKeys(cfg *model.Configuration, sec *secrets.Store) (map[string]string, error) {
	out := map[string]string{}
	if cfg.Networks == nil {
		return out, nil
	}
	var first error
	for id, n := range *cfg.Networks {
		wg, err := n.AsWireGuardNetwork()
		if err != nil || wg.Type != model.WireGuardNetworkTypeWireguard {
			continue
		}
		if sec == nil {
			return out, errors.New("wireguard: no secrets store")
		}
		k, err := sec.WireGuard(id)
		if err == nil {
			var pub string
			if pub, err = PublicKey(k.PrivateKey); err == nil {
				out[id] = pub
				continue
			}
		}
		if first == nil {
			first = fmt.Errorf("the key of network %q: %w", wg.Name, err)
		}
	}
	// the keys that could be derived are returned in any case: the compiler reports the networks
	// without one, each by name
	return out, first
}

// Prune deletes the secrets that none of the given configurations uses: those of objects that are
// gone and those of key generations that are not current in any of them. Pass the committed
// configuration and every candidate that may still be applied: a candidate with a rotated key has
// its keys in the store already.
func Prune(sec *secrets.Store, cfgs ...*model.Configuration) error {
	return PruneKeeping(sec, nil, cfgs...)
}

// PruneKeeping is Prune that also keeps the keys of fallback, the revision the start goes back to when the active one cannot
// be applied (M27), as far as the given configurations have not replaced them: the interface key of a network that is gone,
// and the keys of a client or link peer that is gone. A key that a rotation replaced is retired with the commit of the
// rotation, whatever revision names it, so the fallback to a revision from before the rotation finds no key for that client.
func PruneKeeping(sec *secrets.Store, fallback *model.Configuration, cfgs ...*model.Configuration) error {
	keep := map[string]bool{}
	subjects := map[string]bool{}
	for _, cfg := range cfgs {
		keepKeys(cfg, keep)
		keySubjects(cfg, subjects)
	}
	keepKeysOfGone(fallback, subjects, keep)
	ids, err := sec.IDs()
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !keep[id] {
			if err := sec.DeleteWireGuard(id); err != nil {
				return err
			}
		}
	}
	return nil
}

// keySubjects adds to subjects the ids of the clients and the link peers (LinkPeerKeyID) that cfg names, in any generation.
func keySubjects(cfg *model.Configuration, subjects map[string]bool) {
	forEachWireGuard(cfg, func(id string, wg model.WireGuardNetwork) {
		for cid := range derefMap(wg.Clients) {
			subjects[cid] = true
		}
		if wg.Peer != nil {
			subjects[LinkPeerKeyID(id)] = true
		}
	})
}

// keepKeysOfGone adds to keep the keys cfg uses and subjects does not name: a network's own key while the network is not in
// subjects either, and the keys of a client or link peer that is not.
func keepKeysOfGone(cfg *model.Configuration, subjects, keep map[string]bool) {
	forEachWireGuard(cfg, func(id string, wg model.WireGuardNetwork) {
		for cid, c := range derefMap(wg.Clients) {
			if !subjects[cid] {
				keep[KeyID(cid, generationOf(c.Key))] = true
			}
		}
		if wg.Peer != nil && !subjects[LinkPeerKeyID(id)] {
			keep[KeyID(LinkPeerKeyID(id), generationOf(wg.Peer.Key))] = true
		}
		keep[id] = true
	})
}

func forEachWireGuard(cfg *model.Configuration, f func(id string, wg model.WireGuardNetwork)) {
	if cfg == nil || cfg.Networks == nil {
		return
	}
	for id, n := range *cfg.Networks {
		wg, err := n.AsWireGuardNetwork()
		if err != nil || wg.Type != model.WireGuardNetworkTypeWireguard {
			continue
		}
		f(id, wg)
	}
}

func derefMap[V any](m *map[string]V) map[string]V {
	if m == nil {
		return nil
	}
	return *m
}

func keepKeys(cfg *model.Configuration, keep map[string]bool) {
	if cfg == nil || cfg.Networks == nil {
		return
	}
	for id, n := range *cfg.Networks {
		wg, err := n.AsWireGuardNetwork()
		if err != nil || wg.Type != model.WireGuardNetworkTypeWireguard {
			continue
		}
		keep[id] = true
		if wg.Clients != nil {
			for cid, c := range *wg.Clients {
				keep[KeyID(cid, generationOf(c.Key))] = true
			}
		}
		if wg.Peer != nil {
			keep[KeyID(LinkPeerKeyID(id), generationOf(wg.Peer.Key))] = true
		}
	}
}

// ExportSecrets collects the keys the configuration uses from the store: the secrets block of a
// revision export with `include_secrets=true` (plan §2.15). Objects without stored keys are left out.
func ExportSecrets(cfg *model.Configuration, sec *secrets.Store) (*model.ConfigurationSecrets, error) {
	keep := map[string]bool{}
	keepKeys(cfg, keep)
	ids := make([]string, 0, len(keep))
	for id := range keep {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	type pair = struct {
		PresharedKey *string `json:"preshared_key,omitempty"`
		PrivateKey   *string `json:"private_key,omitempty"`
	}
	out := map[string]pair{}
	for _, id := range ids {
		k, err := sec.WireGuard(id)
		if errors.Is(err, secrets.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		p := pair{}
		if k.PrivateKey != "" {
			v := k.PrivateKey
			p.PrivateKey = &v
		}
		if k.PresharedKey != "" {
			v := k.PresharedKey
			p.PresharedKey = &v
		}
		out[id] = p
	}
	if len(out) == 0 {
		return nil, nil
	}
	return &model.ConfigurationSecrets{Wireguard: &out}, nil
}

// ImportSecrets stores the keys of the secrets block of an imported configuration and returns the
// ids it created. Every key has to be a valid WireGuard key and every id a UUID; nothing is stored
// when one is not. A key that is in the store already is never replaced: the same key is fine, a
// different one is an error (it could belong to the active revision, and replacing it would change
// a live tunnel without a revision).
func ImportSecrets(sec *secrets.Store, in *model.ConfigurationSecrets) (created []string, err error) {
	if in == nil || in.Wireguard == nil {
		return nil, nil
	}
	for id, k := range *in.Wireguard {
		for _, v := range []*string{k.PrivateKey, k.PresharedKey} {
			if v != nil && !ValidKey(*v) {
				return nil, fmt.Errorf("secrets.wireguard.%s: not a valid WireGuard key", id)
			}
		}
	}
	for id, k := range *in.Wireguard {
		var keys secrets.WireGuardKeys
		if k.PrivateKey != nil {
			keys.PrivateKey = *k.PrivateKey
		}
		if k.PresharedKey != nil {
			keys.PresharedKey = *k.PresharedKey
		}
		have, gerr := sec.WireGuard(id)
		switch {
		case gerr == nil:
			if have.PrivateKey != keys.PrivateKey || have.PresharedKey != keys.PresharedKey {
				return created, fmt.Errorf("secrets.wireguard.%s: a different key is stored already", id)
			}
			continue
		case !errors.Is(gerr, secrets.ErrNotFound):
			return created, gerr
		}
		if err := sec.PutWireGuard(id, keys); err != nil {
			return created, err
		}
		created = append(created, id)
	}
	return created, nil
}

// PeerKeyID is the id of the secret record of a client or a link peer with the given key settings
// (its UUID and key generation).
func PeerKeyID(id string, ks *model.WireGuardKeySettings) string { return KeyID(id, generationOf(ks)) }

// MissingKeys lists, by name, the keys cfg needs that the store does not have: the private key of each network's interface,
// and the record of the key generation of each client and link peer whose keys the gateway holds (a generated key pair, or a
// preshared key). The executor cannot set up an interface without its key or a peer without its preshared key, so a revision
// with a missing key is not applied; a generated client without its record has no private key to export. A revision is
// provisioned when it is made and its keys are pruned once no kept revision names them (PruneKeeping), so a revision that
// comes back from elsewhere (`chaosgw schema-restore`, which puts back the revisions of an older release) may name keys that
// are gone.
func MissingKeys(cfg *model.Configuration, sec *secrets.Store) ([]string, error) {
	var missing []string
	type wgNet struct {
		id string
		wg model.WireGuardNetwork
	}
	var nets []wgNet
	forEachWireGuard(cfg, func(id string, wg model.WireGuardNetwork) { nets = append(nets, wgNet{id, wg}) })
	sort.Slice(nets, func(i, j int) bool {
		return nets[i].wg.Name < nets[j].wg.Name || nets[i].wg.Name == nets[j].wg.Name && nets[i].id < nets[j].id
	})
	// peer reports the record of a peer's key generation when the gateway holds a key of it and the record is gone or lacks it
	peer := func(what, id string, ks *model.WireGuardKeySettings) error {
		provided := ks != nil && ks.Mode != nil && *ks.Mode == model.Provided
		psk := ks != nil && ks.PresharedKey != nil && *ks.PresharedKey
		if provided && !psk {
			return nil // the peer's own key pair, and no preshared key: the gateway holds nothing of it
		}
		gen := generationOf(ks)
		rec, err := sec.WireGuard(KeyID(id, gen))
		switch {
		case errors.Is(err, secrets.ErrNotFound):
			missing = append(missing, fmt.Sprintf("the key of %s (generation %d)", what, gen))
		case err != nil:
			return err
		case psk && rec.PresharedKey == "":
			missing = append(missing, fmt.Sprintf("the preshared key of %s (generation %d)", what, gen))
		}
		return nil
	}
	for _, n := range nets {
		k, err := sec.WireGuard(n.id)
		switch {
		case errors.Is(err, secrets.ErrNotFound) || err == nil && k.PrivateKey == "":
			missing = append(missing, fmt.Sprintf("the interface key of WireGuard network %q", n.wg.Name))
		case err != nil:
			return nil, err
		}
		clients := derefMap(n.wg.Clients)
		cids := make([]string, 0, len(clients))
		for cid := range clients {
			cids = append(cids, cid)
		}
		sort.Slice(cids, func(i, j int) bool { return clients[cids[i]].Name < clients[cids[j]].Name })
		for _, cid := range cids {
			if err := peer(fmt.Sprintf("client %q of %q", clients[cid].Name, n.wg.Name), cid, clients[cid].Key); err != nil {
				return nil, err
			}
		}
		if n.wg.Peer != nil {
			if err := peer(fmt.Sprintf("the peer of link %q", n.wg.Name), LinkPeerKeyID(n.id), n.wg.Peer.Key); err != nil {
				return nil, err
			}
		}
	}
	return missing, nil
}
