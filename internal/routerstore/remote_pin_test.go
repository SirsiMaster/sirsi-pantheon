package routerstore

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func mkCert(t *testing.T, cn string, parent *x509.Certificate, parentKey *ecdsa.PrivateKey, isCA bool) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: isCA, BasicConstraintsValid: true}
	signer, signerKey := tmpl, key
	if parent != nil {
		signer, signerKey = parent, parentKey
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signer, &key.PublicKey, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c, key
}

func pinsOf(t *testing.T, certs ...*x509.Certificate) [][32]byte {
	t.Helper()
	var vals []string
	for _, c := range certs {
		vals = append(vals, spkiPin(c))
	}
	p, err := parseSPKIPins(strings.Join(vals, ","))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A pin matches any key in the verified chain, so pinning the CA survives leaf renewal;
// a key that is not in the chain is rejected; so is an empty chain.
func TestCheckPinRequired(t *testing.T) {
	const valid = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	cases := []struct {
		name, url, pin string
		wantErr        bool
	}{
		{"https no pin", "https://router.example.test", "", true},
		{"https malformed pin", "https://router.example.test", "nope", true},
		{"https only commas", "https://router.example.test", " , ", true},
		{"https one bad of two", "https://router.example.test", valid + ",nope", true},
		{"https valid pin", "https://router.example.test", valid, false},
		{"https two valid pins", "https://router.example.test", valid + "," + valid, false},
		{"spool no pin", "spool:///tmp/relay", "", false},
		{"empty URL", "", "", false},
		{"loopback v4", "https://127.0.0.1:8443", "", false},
		{"localhost", "https://localhost:8443", "", false},
		{"loopback v6", "https://[::1]:8443", "", false},
		{"unparseable URL", "https://exa mple.test", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(EnvSPKIPin, c.pin)
			err := CheckPinRequired(c.url)
			if (err != nil) != c.wantErr {
				t.Fatalf("CheckPinRequired(%q, pin=%q) err=%v, wantErr=%v", c.url, c.pin, err, c.wantErr)
			}
			if err != nil && c.url != "https://exa mple.test" && !strings.Contains(err.Error(), EnvSPKIPin) {
				t.Fatalf("error must name %s: %v", EnvSPKIPin, err)
			}
		})
	}
}

func TestPinMatchesAnyKeyInTheVerifiedChain(t *testing.T) {
	ca, caKey := mkCert(t, "ca", nil, nil, true)
	leaf, _ := mkCert(t, "leaf", ca, caKey, false)
	other, _ := mkCert(t, "other", nil, nil, true)
	chains := [][]*x509.Certificate{{leaf, ca}}
	if err := checkPins(chains, pinsOf(t, ca)); err != nil {
		t.Fatalf("a pinned CA key must be accepted: %v", err)
	}
	if err := checkPins(chains, pinsOf(t, leaf)); err != nil {
		t.Fatalf("a pinned leaf key must be accepted: %v", err)
	}
	if err := checkPins(chains, pinsOf(t, other, ca)); err != nil {
		t.Fatalf("one of several pins matching is enough (rotation): %v", err)
	}
	if err := checkPins(chains, pinsOf(t, other)); !errors.Is(err, ErrPinMismatch) {
		t.Fatalf("an unrelated key must be rejected, got %v", err)
	}
	if err := checkPins(nil, pinsOf(t, ca)); !errors.Is(err, ErrPinMismatch) {
		t.Fatalf("no verified chain must be rejected, got %v", err)
	}
}

// End to end over real TLS: only the right pin connects, and a mismatch never reaches the handler.
func TestPinnedClientConnectsOnlyWithTheRightPin(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); _, _ = w.Write([]byte("ok")) }))
	t.Cleanup(srv.Close)
	base := srv.Client().Transport.(*http.Transport).TLSClientConfig // trusts the test CA, as normal verification would
	other, _ := mkCert(t, "other", nil, nil, true)

	good := &http.Client{Transport: &http.Transport{TLSClientConfig: pinnedTLSConfig(base, pinsOf(t, srv.Certificate()))}}
	resp, err := good.Get(srv.URL)
	if err != nil {
		t.Fatalf("the right pin must connect: %v", err)
	}
	_ = resp.Body.Close()
	if hits.Load() != 1 {
		t.Fatalf("handler hits = %d, want 1", hits.Load())
	}

	bad := &http.Client{Transport: &http.Transport{TLSClientConfig: pinnedTLSConfig(base, pinsOf(t, other))}}
	if _, err := bad.Get(srv.URL); err == nil || !strings.Contains(err.Error(), "pin mismatch") {
		t.Fatalf("a wrong pin must fail with a pin mismatch, got %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("a pin mismatch must stop before the handler (hits = %d)", hits.Load())
	}

	// And the pin is on top of normal verification, never instead of it: a server the base
	// config does not trust is refused even though its key IS pinned.
	untrusting := &http.Client{Transport: &http.Transport{TLSClientConfig: pinnedTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12}, pinsOf(t, srv.Certificate()))}}
	if _, err := untrusting.Get(srv.URL); err == nil {
		t.Fatal("pinning must not bypass certificate verification")
	}
}

// Misconfiguration refuses to connect; it never degrades to unpinned.
func TestPinMisconfigurationFailsClosed(t *testing.T) {
	if pinTransport("", "https://x") != nil || pinTransport("   ", "https://x") != nil {
		t.Fatal("no pin configured must leave the default transport alone")
	}
	good := spkiPin(func() *x509.Certificate { c, _ := mkCert(t, "c", nil, nil, true); return c }())
	for name, c := range map[string]struct{ env, base string }{
		"not base64":    {"%%%not-base64%%%", "https://x"},
		"wrong length":  {"AAAA", "https://x"},
		"only commas":   {" , ,", "https://x"},
		"http url":      {good, "http://x"},
		"missing https": {good, "x.example"},
	} {
		rt := pinTransport(c.env, c.base)
		if _, ok := rt.(failClosedTransport); !ok {
			t.Errorf("%s: want a fail-closed transport, got %T", name, rt)
			continue
		}
		if _, err := rt.RoundTrip(httptest.NewRequest("GET", "https://x/", nil)); err == nil {
			t.Errorf("%s: a fail-closed transport must error", name)
		}
	}
	if _, ok := pinTransport(good, "https://x").(*http.Transport); !ok {
		t.Fatal("a valid pin on an https URL must yield a real pinned transport")
	}
}

// Through the real constructor: the environment variable is what turns pinning on.
func TestRemoteStoreHonorsTheEnvironmentPin(t *testing.T) {
	t.Setenv(EnvSPKIPin, "")
	if rs := NewRemoteStore("https://router.example", "tok"); rs.client.Transport != nil {
		t.Fatal("with no pin configured the transport must be the untouched default")
	}
	t.Setenv(EnvSPKIPin, "AAAA")
	rs := NewRemoteStore("https://router.example", "tok")
	if _, ok := rs.client.Transport.(failClosedTransport); !ok {
		t.Fatalf("a malformed env pin must fail closed, got %T", rs.client.Transport)
	}
	if _, err := rs.Get("anything"); err == nil || !strings.Contains(err.Error(), EnvSPKIPin) {
		t.Fatalf("calls must fail naming %s, got %v", EnvSPKIPin, err)
	}
}

// The relay holds the host token, so the pin must bind the RELAY's client, not only the CLI's.
// (Found in review: the relay built its own client and never saw the pin.)
func TestRelayClientEnforcesThePin(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); _, _ = w.Write([]byte("ok")) }))
	t.Cleanup(srv.Close)
	trusted := srv.Client().Transport.(*http.Transport).TLSClientConfig // the test CA, as normal verification
	other, _ := mkCert(t, "other", nil, nil, true)

	t.Setenv(EnvSPKIPin, spkiPin(other))
	c, err := relayClient(srv.URL, trusted)
	if err != nil {
		t.Fatalf("a well-formed pin must build a client: %v", err)
	}
	if _, err := c.Get(srv.URL); err == nil || !strings.Contains(err.Error(), "pin mismatch") {
		t.Fatalf("the relay must refuse a server whose key is not pinned, got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("a pin mismatch must stop before the handler (hits=%d): the host token would have been sent", hits.Load())
	}

	t.Setenv(EnvSPKIPin, spkiPin(srv.Certificate())+","+spkiPin(other))
	c, err = relayClient(srv.URL, trusted)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatalf("the relay must reach a server whose key is pinned: %v", err)
	}
	_ = resp.Body.Close()
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}
	// The relay's own transport settings survive pinning.
	tr := c.Transport.(*http.Transport)
	if !tr.DisableKeepAlives || tr.ResponseHeaderTimeout == 0 {
		t.Fatalf("pinning must not drop the relay's no-keepalive and header-timeout settings: %+v", tr)
	}
}

// A relay told to pin but given a bad pin must refuse to start, never forward unpinned.
func TestRelayRefusesToStartOnAMalformedPin(t *testing.T) {
	for name, c := range map[string]struct{ pin, base string }{
		"malformed":  {"AAAA", "https://router.example"},
		"http url":   {spkiPin(func() *x509.Certificate { x, _ := mkCert(t, "x", nil, nil, true); return x }()), "http://router.example"},
		"empty list": {" , ", "https://router.example"},
	} {
		t.Setenv(EnvSPKIPin, c.pin)
		rl := &Relay{Spool: t.TempDir(), Base: c.base, Token: "tok"}
		err := rl.Serve(t.Context())
		if err == nil || !strings.Contains(err.Error(), EnvSPKIPin) {
			t.Errorf("%s: Serve must refuse to start naming %s, got %v", name, EnvSPKIPin, err)
		}
	}
	t.Setenv(EnvSPKIPin, "")
	if c, err := relayClient("https://router.example", &tls.Config{MinVersion: tls.VersionTLS12}); err != nil || c.Transport.(*http.Transport).TLSClientConfig == nil {
		// no pin: still a normal TLS client built from the supplied base config
		t.Fatalf("with no pin the relay builds an ordinary client: %v", err)
	}
}
