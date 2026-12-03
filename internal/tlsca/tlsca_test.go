package tlsca

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newCA(t *testing.T) (*x509.Certificate, *ecdsa.PrivateKey, []byte) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Homelab Test Root CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return c, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func leaf(t *testing.T, ca *x509.Certificate, caKey *ecdsa.PrivateKey) (tls.Certificate, []byte) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "movierip.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestCustomCAAddsToSystemRoots(t *testing.T) {
	ca, caKey, caPEM := newCA(t)
	srvCert, leafPEM := leaf(t, ca, caKey)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{srvCert}}
	srv.StartTLS()
	defer srv.Close()

	SystemCADir = t.TempDir() // don't read the host's directory
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := &http.Client{Timeout: 5 * time.Second} // uses http.DefaultTransport, like KyberForge

	// 1. Unknown CA: explicit, actionable error.
	_, err := client.Get(srv.URL)
	if err == nil {
		t.Fatal("expected TLS failure before the CA is trusted")
	}
	msg := Explain(err)
	if !strings.Contains(msg, "certificate signed by unknown authority") || !strings.Contains(msg, "CUSTOM_CA_CERT") || !strings.Contains(msg, "Homelab Test Root CA") {
		t.Fatalf("unhelpful message: %s", msg)
	}

	// 2. CUSTOM_CA_CERT as a .pem file (update-ca-certificates would ignore .pem).
	dir := t.TempDir()
	caFile := filepath.Join(dir, "homelab.pem")
	os.WriteFile(caFile, caPEM, 0o644)
	t.Setenv("CUSTOM_CA_CERT", caFile)
	t.Setenv("SSL_CERT_FILE", "")
	st := Setup(log)
	if len(st.Certs) != 1 || st.Certs[0].TrustedBy != "kyberforge" || !st.AddedToTransport || len(st.Errors) != 0 {
		t.Fatalf("status: %+v", st)
	}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("custom CA not trusted after Setup: %v", err)
	}
	resp.Body.Close()
	// System roots are kept (public HTTPS keeps working).
	if st.SystemRoots == 0 {
		t.Log("host has no system roots; skipping public-roots assertion")
	} else if pool := http.DefaultTransport.(*http.Transport).TLSClientConfig.RootCAs; len(pool.Subjects()) <= st.SystemRoots { //nolint:staticcheck
		t.Fatalf("custom pool lost system roots: %d <= %d", len(pool.Subjects()), st.SystemRoots) //nolint:staticcheck
	}

	// 3. Inline PEM plus a leaf certificate by mistake: flagged, not fatal.
	t.Setenv("CUSTOM_CA_CERT", string(caPEM)+string(leafPEM))
	st = Setup(log)
	var problem string
	for _, c := range st.Certs {
		problem += c.Problem
	}
	if len(st.Certs) != 2 || !strings.Contains(problem, "not a CA certificate") {
		t.Fatalf("expected leaf to be flagged: %+v", st.Certs)
	}

	// 4. Garbage input is reported.
	bad := filepath.Join(dir, "bad.crt")
	os.WriteFile(bad, []byte("not a cert"), 0o644)
	t.Setenv("CUSTOM_CA_CERT", bad+","+filepath.Join(dir, "missing.pem"))
	st = Setup(log)
	if len(st.Errors) != 2 {
		t.Fatalf("expected 2 errors, got %v", st.Errors)
	}
}
