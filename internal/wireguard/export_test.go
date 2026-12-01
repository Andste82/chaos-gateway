package wireguard

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"image/png"
	"io"
	"strings"
	"testing"

	"github.com/makiuchi-d/gozxing"
	zqr "github.com/makiuchi-d/gozxing/qrcode"
	qrcode "github.com/skip2/go-qrcode"

	"github.com/Andste82/chaos-gateway/internal/domain"
	"github.com/Andste82/chaos-gateway/internal/model"
	"github.com/Andste82/chaos-gateway/internal/secrets"
)

func exportSetup(t *testing.T) (ExportInput, string, string, string, *secrets.Store) {
	t.Helper()
	sec := store(t)
	norm, errs := domain.Normalize(example(t)) // a stored configuration names objects by UUID
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	cfg, err := Provision(norm, sec)
	if err != nil {
		t.Fatal(err)
	}
	hubID, _, linkID, _ := networks(t, cfg)
	cid, _ := firstClient(t, cfg)
	return ExportInput{Config: cfg, Secrets: sec, UplinkAddress: "203.0.113.1"}, hubID, cid, linkID, sec
}

func TestClientConfigHasEverythingTheClientNeeds(t *testing.T) {
	in, hubID, cid, _, sec := exportSetup(t)
	e, err := ClientConfig(in, hubID, cid)
	if err != nil {
		t.Fatal(err)
	}
	ck, _ := sec.WireGuard(cid)
	ik, _ := sec.WireGuard(hubID)
	gwPub, _ := PublicKey(ik.PrivateKey)
	if !e.HasPrivateKey || !e.Secret() || e.Name != "lab-rA" {
		t.Fatalf("%+v", e)
	}
	for _, want := range []string{
		"[Interface]\nPrivateKey = " + ck.PrivateKey + "\n",
		"Address = 10.99.0.2/32\n",
		"DNS = 10.99.0.1\n", // dns mode gateway: the hub address
		"MTU = 1420\n",
		"[Peer]\nPublicKey = " + gwPub + "\n",
		"PresharedKey = " + ck.PresharedKey + "\n",
		"Endpoint = gw.example.net:51820\n", // the example names a public endpoint
		"PersistentKeepalive = 25\n",
	} {
		if !strings.Contains(e.Conf, want) {
			t.Errorf("the configuration lacks %q:\n%s", want, e.Conf)
		}
	}
	// the tunnel subnet and what the client may reach
	if !strings.Contains(e.Conf, "AllowedIPs = 10.10.0.0/24, 10.99.0.0/24\n") {
		t.Errorf("AllowedIPs:\n%s", e.Conf)
	}
}

func TestTheEndpointDefaultsToTheUplinkAddress(t *testing.T) {
	in, hubID, cid, _, _ := exportSetup(t)
	n := (*in.Config.Networks)[hubID]
	wg, _ := n.AsWireGuardNetwork()
	wg.Endpoint = nil
	_ = n.FromWireGuardNetwork(wg)
	(*in.Config.Networks)[hubID] = n
	e, err := ClientConfig(in, hubID, cid)
	if err != nil || !strings.Contains(e.Conf, "Endpoint = 203.0.113.1:51820\n") {
		t.Fatalf("%v\n%s", err, e.Conf)
	}
	in.UplinkAddress = ""
	if _, err := ClientConfig(in, hubID, cid); err == nil {
		t.Error("no endpoint at all must be an error")
	}
}

func TestFullTunnelAndCustomDNS(t *testing.T) {
	in, hubID, cid, _, _ := exportSetup(t)
	n := (*in.Config.Networks)[hubID]
	wg, _ := n.AsWireGuardNetwork()
	c := (*wg.Clients)[cid]
	up := model.MatrixEndpointUplink(true)
	reach := append(*c.Reachable, model.MatrixEndpoint{Uplink: &up})
	c.Reachable = &reach
	mode := model.WireGuardClientDnsMode("custom")
	c.Dns = &model.WireGuardClientDns{Mode: &mode, Servers: &[]string{"9.9.9.9", "1.1.1.1"}}
	(*wg.Clients)[cid] = c
	_ = n.FromWireGuardNetwork(wg)
	(*in.Config.Networks)[hubID] = n
	e, err := ClientConfig(in, hubID, cid)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.Conf, "AllowedIPs = 0.0.0.0/0\n") || !strings.Contains(e.Conf, "DNS = 9.9.9.9, 1.1.1.1\n") {
		t.Errorf("%s", e.Conf)
	}
}

// #167: the keys of a client are stored under its UUID, not its name. A renamed client, provisioned again as
// every apply does, exports the same private, public and preshared keys; only its name changes, in the export's
// name (the file name) and in the comment line, so the file a device already has keeps working.
func TestARenamedClientExportsTheSameKeysUnderItsNewName(t *testing.T) {
	in, hubID, cid, _, sec := exportSetup(t)
	before, err := ClientConfig(in, hubID, cid)
	if err != nil {
		t.Fatal(err)
	}
	keysBefore, _ := sec.WireGuard(cid)

	n := (*in.Config.Networks)[hubID]
	wg, _ := n.AsWireGuardNetwork()
	c := (*wg.Clients)[cid]
	oldName := c.Name
	c.Name = "lab-rD"
	(*wg.Clients)[cid] = c
	_ = n.FromWireGuardNetwork(wg)
	(*in.Config.Networks)[hubID] = n
	cfg, err := Provision(in.Config, sec)
	if err != nil {
		t.Fatal(err)
	}
	in.Config = cfg
	after, err := ClientConfig(in, hubID, cid)
	if err != nil {
		t.Fatal(err)
	}
	keysAfter, _ := sec.WireGuard(cid)
	if keysAfter != keysBefore {
		t.Errorf("the rename changed the stored keys")
	}
	if after.Name != "lab-rD" || !after.HasPrivateKey {
		t.Errorf("the export after the rename: %+v", after)
	}
	wantBefore := "# Chaos Gateway: " + oldName + " on " + wg.Name + "\n"
	wantAfter := "# Chaos Gateway: lab-rD on " + wg.Name + "\n"
	if !strings.HasPrefix(before.Conf, wantBefore) || !strings.HasPrefix(after.Conf, wantAfter) {
		t.Fatalf("the comment lines:\n%s\n%s", before.Conf, after.Conf)
	}
	if strings.TrimPrefix(after.Conf, wantAfter) != strings.TrimPrefix(before.Conf, wantBefore) {
		t.Errorf("the export differs in more than its comment line:\n%s\n---\n%s", before.Conf, after.Conf)
	}
	if !strings.Contains(after.Conf, "PrivateKey = "+keysBefore.PrivateKey+"\n") || !strings.Contains(after.Conf, "PresharedKey = "+keysBefore.PresharedKey+"\n") {
		t.Errorf("the keys of the export changed:\n%s", after.Conf)
	}
}

func TestAProvidedKeyHasAPlaceholderAndADeletedKeyToo(t *testing.T) {
	in, hubID, cid, _, sec := exportSetup(t)
	k, _ := sec.WireGuard(cid)
	k.PrivateKey = ""
	_ = sec.PutWireGuard(cid, k)
	e, err := ClientConfig(in, hubID, cid)
	if err != nil {
		t.Fatal(err)
	}
	if e.HasPrivateKey || e.Secret() || !strings.Contains(e.Conf, "PrivateKey = "+PrivateKeyPlaceholder) {
		t.Errorf("%+v\n%s", e, e.Conf)
	}
}

func TestExportOnceDeletesThePrivateKeyAfterTheFirstExport(t *testing.T) {
	in, hubID, cid, _, sec := exportSetup(t)
	// the example client does not ask for export once: nothing happens
	if done, err := ConsumePrivateKey(in, hubID, cid); err != nil || done {
		t.Fatalf("%v %v", done, err)
	}
	n := (*in.Config.Networks)[hubID]
	wg, _ := n.AsWireGuardNetwork()
	c := (*wg.Clients)[cid]
	once := true
	c.Key.ExportOnce = &once
	(*wg.Clients)[cid] = c
	_ = n.FromWireGuardNetwork(wg)
	(*in.Config.Networks)[hubID] = n

	first, err := ClientConfig(in, hubID, cid)
	if err != nil || !first.HasPrivateKey {
		t.Fatal(err)
	}
	if done, err := ConsumePrivateKey(in, hubID, cid); err != nil || !done {
		t.Fatalf("%v %v", done, err)
	}
	k, _ := sec.WireGuard(cid)
	if k.PrivateKey != "" || !k.Exported || k.PresharedKey == "" {
		t.Errorf("%+v: the private key goes, the rest stays", k)
	}
	second, _ := ClientConfig(in, hubID, cid)
	if second.HasPrivateKey || !strings.Contains(second.Conf, PrivateKeyPlaceholder) {
		t.Errorf("a second export must not have the key:\n%s", second.Conf)
	}
	if done, _ := ConsumePrivateKey(in, hubID, cid); done {
		t.Error("consumed twice")
	}
}

func TestLinkRemoteConfig(t *testing.T) {
	in, _, _, linkID, sec := exportSetup(t)
	// the example's link peer has a provided key: placeholder
	e, err := LinkRemoteConfig(in, linkID)
	if err != nil {
		t.Fatal(err)
	}
	ik, _ := sec.WireGuard(linkID)
	gwPub, _ := PublicKey(ik.PrivateKey)
	for _, want := range []string{"Address = 10.255.0.1/31\n", "Table = off\n", "[Peer]\nPublicKey = " + gwPub + "\n", "AllowedIPs = 0.0.0.0/0\n", "PrivateKey = " + PrivateKeyPlaceholder} {
		if !strings.Contains(e.Conf, want) {
			t.Errorf("lacks %q:\n%s", want, e.Conf)
		}
	}
	// the gateway initiates (the example gives the remote endpoint): the remote side listens and needs no endpoint
	if !strings.Contains(e.Conf, "ListenPort = 51821\n") || strings.Contains(e.Conf, "Endpoint =") {
		t.Errorf("the remote side listens where the gateway connects:\n%s", e.Conf)
	}
	// the remote side initiates: it needs the gateway's endpoint and a keepalive
	n := (*in.Config.Networks)[linkID]
	wg, _ := n.AsWireGuardNetwork()
	wg.Peer.Endpoint = nil
	_ = n.FromWireGuardNetwork(wg)
	(*in.Config.Networks)[linkID] = n
	e, err = LinkRemoteConfig(in, linkID)
	if err != nil || !strings.Contains(e.Conf, "Endpoint = 203.0.113.1:51821\n") || !strings.Contains(e.Conf, "PersistentKeepalive = 25\n") || strings.Contains(e.Conf, "ListenPort") {
		t.Fatalf("%v\n%s", err, e.Conf)
	}
}

// M4c-05 test: a link carrying Babel gets an IPv6 entry in its remote config's AllowedIPs too, the
// same reason the gateway's own side of the link does.
func TestLinkRemoteConfigAddsAnIPv6DefaultRouteForBabel(t *testing.T) {
	in, _, _, linkID, _ := exportSetup(t)
	asn := int64(65001)
	in.Config.Routing = &model.Routing{Asn: &asn, Protocols: &map[string]model.RoutingProtocol{
		"44444444-5555-4666-8777-888888888888": {Name: "b", Type: model.RoutingProtocolTypeBabel, Link: linkID},
	}}
	e, err := LinkRemoteConfig(in, linkID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.Conf, "AllowedIPs = 0.0.0.0/0, ::/0\n") {
		t.Errorf("no IPv6 allowed ip for Babel:\n%s", e.Conf)
	}
}

func TestExportErrors(t *testing.T) {
	in, hubID, cid, linkID, _ := exportSetup(t)
	if _, err := ClientConfig(in, "00000000-0000-4000-8000-000000000000", cid); err == nil {
		t.Error("unknown network")
	}
	if _, err := ClientConfig(in, hubID, "00000000-0000-4000-8000-000000000000"); err == nil {
		t.Error("unknown client")
	}
	if _, err := ClientConfig(in, linkID, cid); err == nil {
		t.Error("a link has no clients")
	}
	if _, err := LinkRemoteConfig(in, hubID); err == nil {
		t.Error("a hub is no link")
	}
}

func tryDecodeQR(pngBytes []byte) (string, error) {
	img, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		return "", err
	}
	bmp, err := gozxing.NewBinaryBitmapFromImage(img)
	if err != nil {
		return "", err
	}
	// a generated code and nothing else around it (see TestEveryQRCodeDecodes)
	res, err := zqr.NewQRCodeReader().Decode(bmp, map[gozxing.DecodeHintType]interface{}{gozxing.DecodeHintType_PURE_BARCODE: true})
	if err != nil {
		return "", err
	}
	return res.GetText(), nil
}

func TestEveryQRCodeDecodes(t *testing.T) {
	// configurations with random keys, as the export makes them. Scaled by rounding, as go-qrcode
	// does it, a module was 6 or 7 pixels wide and about one dense code in a hundred did not decode
	// ("NotFoundException: dimension"); each module is a whole number of pixels now, and the decode
	// of the tests is told that the image is the code alone (gozxing's finder-pattern detection still
	// misses about one code in a hundred that jsQR and phones read)
	for i := range 100 {
		conf := fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = 10.99.0.%d/32\nDNS = 10.99.0.1\n\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nAllowedIPs = 10.99.0.0/24, 10.10.0.0/24\nEndpoint = 203.0.113.1:51820\nPersistentKeepalive = 25\n",
			randomKey(), i+2, randomKey(), randomKey())
		pngBytes, err := QRPNG(conf, 512)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := tryDecodeQR(pngBytes); err != nil || got != conf {
			t.Fatalf("code %d does not decode to its configuration: %v\n%s", i, err, conf)
		}
		if i%10 == 0 {
			wholePixelModules(t, conf, pngBytes)
		}
	}
}

// wholePixelModules checks that the image is 512 × 512 and every module of the code is a square of
// whole pixels of one color.
func wholePixelModules(t *testing.T, conf string, pngBytes []byte) {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 512 || b.Dy() != 512 {
		t.Fatalf("the image is %v", b)
	}
	q, err := qrcode.New(conf, qrcode.Low)
	if err != nil {
		t.Fatal(err)
	}
	bm := q.Bitmap()
	scale := 512 / len(bm)
	off := (512 - len(bm)*scale) / 2
	for y := range 512 {
		for x := range 512 {
			r, _, _, _ := img.At(x, y).RGBA()
			dark := r == 0
			mx, my := (x-off)/scale, (y-off)/scale
			want := x >= off && y >= off && mx < len(bm) && my < len(bm) && bm[my][mx]
			if dark != want {
				t.Fatalf("pixel (%d, %d) is dark=%v, its module (%d, %d) dark=%v", x, y, dark, mx, my, want)
			}
		}
	}
}

func randomKey() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

func TestTheQRCodeDecodesToTheFile(t *testing.T) {
	in, hubID, cid, _, _ := exportSetup(t)
	e, err := ClientConfig(in, hubID, cid)
	if err != nil {
		t.Fatal(err)
	}
	pngBytes, err := QRPNG(e.Conf, 512)
	if err != nil {
		t.Fatal(err)
	}
	if decoded, err := tryDecodeQR(pngBytes); err != nil || decoded != e.Conf {
		t.Fatalf("the QR code does not decode to the file: %v\n%q\n%q", err, decoded, e.Conf)
	}
	svg, err := QRSVG(e.Conf)
	if err != nil || !strings.HasPrefix(svg, "<svg") || !strings.Contains(svg, "<path") || strings.Contains(svg, e.Conf[:20]) {
		t.Errorf("svg: %v %.80s", err, svg)
	}
	if _, err := QRPNG(strings.Repeat("x", MaxQRBytes+1), 256); err == nil {
		t.Error("a configuration that does not fit must be refused")
	}
	if _, err := QRSVG(strings.Repeat("x", MaxQRBytes+1)); err == nil {
		t.Error("svg: too large")
	}
}

func TestZipHoldsOneFilePerExportInNameOrder(t *testing.T) {
	data, err := Zip([]Export{{Name: "b client", Conf: "B"}, {Name: "a", Conf: "A"}, {Name: "../evil", Conf: "E"}, {Name: "a", Conf: "A2"}})
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	content := map[string]string{}
	for _, f := range zr.File {
		names = append(names, f.Name)
		r, _ := f.Open()
		b, _ := io.ReadAll(r)
		_ = r.Close()
		content[f.Name] = string(b)
		if strings.Contains(f.Name, "/") || strings.Contains(f.Name, "..") {
			t.Errorf("unsafe name %q", f.Name)
		}
	}
	if len(names) != 4 {
		t.Errorf("names %v", names)
	}
	if content["a.conf"] != "A" || content["_a.conf"] != "A2" || content["b_client.conf"] != "B" {
		t.Errorf("content %v", content)
	}
}

func TestTheClientConfigCarriesWhatTheMatrixLetsReachTheClient(t *testing.T) {
	in, hubID, cid, _, _ := exportSetup(t)
	// without a reachable list and without matrix entries the client carries its tunnel subnet only
	n := (*in.Config.Networks)[hubID]
	wg, _ := n.AsWireGuardNetwork()
	c := (*wg.Clients)[cid]
	c.Reachable = nil
	(*wg.Clients)[cid] = c
	_ = n.FromWireGuardNetwork(wg)
	(*in.Config.Networks)[hubID] = n
	e, _ := ClientConfig(in, hubID, cid)
	if !strings.Contains(e.Conf, "AllowedIPs = 10.99.0.0/24\n") {
		t.Fatalf("%s", e.Conf)
	}
	// an entry that allows a test network to reach the hub: the decrypted packets of that network
	// are only accepted by the client when their source is in AllowedIPs
	iot := ""
	for id, nn := range *in.Config.Networks {
		if disc, _ := nn.Discriminator(); disc == "lan" {
			iot = id
		}
	}
	hub := hubID
	in.Config.AccessMatrix = &model.AccessMatrix{Entries: &[]model.MatrixEntry{
		{From: model.MatrixEndpoint{Network: &iot}, To: model.MatrixEndpoint{Network: &hub}, Policy: model.MatrixEntryPolicyAllow},
	}}
	e, _ = ClientConfig(in, hubID, cid)
	if !strings.Contains(e.Conf, "AllowedIPs = 10.10.0.0/24, 10.99.0.0/24\n") {
		t.Errorf("a network that may reach the hub must be in the client's AllowedIPs:\n%s", e.Conf)
	}
	// a deny entry, and an entry from the uplink, add nothing
	up := model.MatrixEndpointUplink(true)
	in.Config.AccessMatrix = &model.AccessMatrix{Entries: &[]model.MatrixEntry{
		{From: model.MatrixEndpoint{Network: &iot}, To: model.MatrixEndpoint{Network: &hub}, Policy: model.MatrixEntryPolicyDeny},
		{From: model.MatrixEndpoint{Uplink: &up}, To: model.MatrixEndpoint{Network: &hub}, Policy: model.MatrixEntryPolicyAllow},
	}}
	e, _ = ClientConfig(in, hubID, cid)
	if !strings.Contains(e.Conf, "AllowedIPs = 10.99.0.0/24\n") {
		t.Errorf("%s", e.Conf)
	}
	// reachable management: the allowed sources
	m := model.MatrixEndpointManagement(true)
	c.Reachable = &[]model.MatrixEndpoint{{Management: &m}}
	(*wg.Clients)[cid] = c
	_ = n.FromWireGuardNetwork(wg)
	(*in.Config.Networks)[hubID] = n
	e, _ = ClientConfig(in, hubID, cid)
	if !strings.Contains(e.Conf, "192.168.88.0/24") {
		t.Errorf("the management network is in the list of a client that may reach it:\n%s", e.Conf)
	}
}

func TestSecretsExportImportRoundTrip(t *testing.T) {
	in, hubID, cid, _, sec := exportSetup(t)
	out, err := ExportSecrets(in.Config, sec)
	if err != nil || out == nil || out.Wireguard == nil {
		t.Fatalf("%v %+v", err, out)
	}
	ws := *out.Wireguard
	for _, id := range []string{hubID, cid} {
		if k, ok := ws[id]; !ok || k.PrivateKey == nil || *k.PrivateKey == "" {
			t.Errorf("the keys of %s are not exported", id)
		}
	}
	if k := ws[cid]; k.PresharedKey == nil {
		t.Error("the preshared key of the client is not exported")
	}
	// the copy in a fresh store has the same keys
	fresh := store(t)
	if _, err := ImportSecrets(fresh, out); err != nil {
		t.Fatal(err)
	}
	a, _ := sec.WireGuard(cid)
	b, _ := fresh.WireGuard(cid)
	if a.PrivateKey != b.PrivateKey || a.PresharedKey != b.PresharedKey {
		t.Errorf("%+v %+v", a, b)
	}
	// nothing is stored when a key is bad
	bad := "not-a-key"
	other := store(t)
	_, err = ImportSecrets(other, &model.ConfigurationSecrets{Wireguard: &map[string]struct {
		PresharedKey *string `json:"preshared_key,omitempty"`
		PrivateKey   *string `json:"private_key,omitempty"`
	}{hubID: {PrivateKey: &bad}}})
	if err == nil {
		t.Fatal("a bad key was imported")
	}
	if ids, _ := other.IDs(); len(ids) != 0 {
		t.Errorf("%v", ids)
	}
	if _, err := ImportSecrets(other, nil); err != nil {
		t.Error(err)
	}
	// an export of a configuration without stored keys has no secrets block
	empty, err := ExportSecrets(in.Config, store(t))
	if err != nil || empty != nil {
		t.Errorf("%v %v", empty, err)
	}
}

func TestDeletePrivateKeyKeepsThePresharedKey(t *testing.T) {
	in, hubID, cid, _, sec := exportSetup(t)
	before, _ := sec.WireGuard(cid)
	done, err := DeletePrivateKey(in, hubID, cid)
	if err != nil || !done {
		t.Fatalf("%v %v", done, err)
	}
	after, _ := sec.WireGuard(cid)
	if after.PrivateKey != "" || after.PresharedKey != before.PresharedKey || before.PresharedKey == "" {
		t.Errorf("%+v", after)
	}
	if done, err := DeletePrivateKey(in, hubID, cid); err != nil || done {
		t.Errorf("a second delete: %v %v", done, err)
	}
	e, err := ClientConfig(in, hubID, cid)
	if err != nil || e.HasPrivateKey || !strings.Contains(e.Conf, "PrivateKey = "+PrivateKeyPlaceholder) {
		t.Errorf("%v\n%s", err, e.Conf)
	}
	if done, err := DeletePrivateKey(in, hubID, "00000000-0000-4000-8000-000000000000"); err != nil || done {
		t.Errorf("an unknown client: %v %v", done, err)
	}
}

func TestImportNeverReplacesAStoredKey(t *testing.T) {
	in, hubID, _, _, sec := exportSetup(t)
	out, _ := ExportSecrets(in.Config, sec)
	// the same keys again: nothing created, no error
	created, err := ImportSecrets(sec, out)
	if err != nil || len(created) != 0 {
		t.Fatalf("%v %v", created, err)
	}
	// another key for an id that is in use is refused and changes nothing
	other, _ := GeneratePrivateKey()
	before, _ := sec.WireGuard(hubID)
	_, err = ImportSecrets(sec, &model.ConfigurationSecrets{Wireguard: &map[string]struct {
		PresharedKey *string `json:"preshared_key,omitempty"`
		PrivateKey   *string `json:"private_key,omitempty"`
	}{hubID: {PrivateKey: &other}}})
	if err == nil || !strings.Contains(err.Error(), "different key") {
		t.Fatalf("%v", err)
	}
	if after, _ := sec.WireGuard(hubID); after.PrivateKey != before.PrivateKey {
		t.Error("a stored key was replaced")
	}
}
