// Package tlsca makes KyberForge trust a custom (homelab) root CA in addition
// to the system roots, reports whether it is trusted, and turns TLS
// verification failures into actionable messages.
//
// There is exactly one way to configure it:
//
//	environment:
//	  - CUSTOM_CA_CERT=/certs/homelab-root.pem   # one PEM file; put several CAs in it if needed
//	volumes:
//	  - ./certs:/certs:ro
//
// The CA is added on top of the system roots (unlike SSL_CERT_FILE, which makes
// Go trust only that file), so internal services and public HTTPS endpoints
// (GitHub plugin repositories, proxy.golang.org) both keep working.
package tlsca

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// LocalCADir is where people often mount CAs on Debian/Ubuntu; KyberForge
// doesn't read it (CUSTOM_CA_CERT is the one supported option) but warns.
var LocalCADir = "/usr/local/share/ca-certificates"

// DefaultBundle is the system bundle Go reads on Debian/Ubuntu.
const DefaultBundle = "/etc/ssl/certs/ca-certificates.crt"

// Cert describes one custom CA certificate.
type Cert struct {
	Source    string    `json:"source"`
	Subject   string    `json:"subject"`
	Issuer    string    `json:"issuer"`
	NotAfter  time.Time `json:"not_after"`
	Expired   bool      `json:"expired"`
	IsCA      bool      `json:"is_ca"`
	SHA256    string    `json:"sha256"`
	TrustedBy string    `json:"trusted_by"` // "system" (OS store) | "kyberforge" (added at startup) | ""
	Problem   string    `json:"problem,omitempty"`
}

// Status is reported on the About page.
type Status struct {
	CustomCAEnv      string   `json:"custom_ca_cert"`
	SSLCertFile      string   `json:"ssl_cert_file"`
	SSLCertDir       string   `json:"ssl_cert_dir"`
	SystemRoots      int      `json:"system_roots"` // -1 if the system pool could not be loaded
	Certs            []Cert   `json:"certs"`
	Errors           []string `json:"errors"`
	Warnings         []string `json:"warnings"`
	AddedToTransport bool     `json:"added_to_transport"`
}

var (
	mu     sync.RWMutex
	status = &Status{Certs: []Cert{}, Errors: []string{}, Warnings: []string{}}
)

// Current returns the status computed by Setup.
func Current() Status {
	mu.RLock()
	defer mu.RUnlock()
	s := *status
	return s
}

type pemSource struct {
	name string
	data []byte
}

// collect reads the PEM file named by CUSTOM_CA_CERT.
func collect(env string, st *Status) []pemSource {
	p := strings.TrimSpace(env)
	if p == "" {
		return nil
	}
	if strings.Contains(p, "-----BEGIN") || strings.Contains(p, ",") {
		st.Errors = append(st.Errors, "CUSTOM_CA_CERT must be the path of one PEM file (e.g. /certs/homelab-root.pem in a folder mounted with ./certs:/certs:ro); to trust several CAs, put them all in that file")
		return nil
	}
	fi, err := os.Stat(p)
	switch {
	case err != nil:
		st.Errors = append(st.Errors, fmt.Sprintf("CUSTOM_CA_CERT=%s: %v (is ./certs mounted at /certs?)", p, err))
		return nil
	case fi.IsDir():
		st.Errors = append(st.Errors, fmt.Sprintf("CUSTOM_CA_CERT=%s is a directory; point it at the PEM file inside, e.g. %s/homelab-root.pem", p, strings.TrimRight(p, "/")))
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		st.Errors = append(st.Errors, fmt.Sprintf("cannot read CUSTOM_CA_CERT=%s: %v", p, err))
		return nil
	}
	return []pemSource{{p, b}}
}

func fingerprint(c *x509.Certificate) string {
	s := sha256.Sum256(c.Raw)
	return hex.EncodeToString(s[:])
}

// Setup loads the custom CA, adds them to http.DefaultTransport on top of the
// system roots and records a status for the UI. It is safe to call once at
// startup; all KyberForge HTTP clients use the default transport.
func Setup(log *slog.Logger) Status {
	st := &Status{CustomCAEnv: os.Getenv("CUSTOM_CA_CERT"), SSLCertFile: os.Getenv("SSL_CERT_FILE"), SSLCertDir: os.Getenv("SSL_CERT_DIR"),
		Certs: []Cert{}, Errors: []string{}, Warnings: []string{}}
	if strings.Contains(st.CustomCAEnv, "-----BEGIN") {
		st.CustomCAEnv = "(PEM text — not supported, use a file path)"
	}
	if f := st.SSLCertFile; f != "" && f != DefaultBundle && os.Getenv("KF_CA_BUNDLE_MERGED") != "1" {
		st.Warnings = append(st.Warnings, fmt.Sprintf("SSL_CERT_FILE=%s is set: it replaces the system roots, so if it holds only your CA, public HTTPS (GitHub, proxy.golang.org) fails. Remove it and use CUSTOM_CA_CERT=/certs/<your-ca>.pem instead, which adds to the system roots.", f))
	}
	if m, _ := filepath.Glob(filepath.Join(LocalCADir, "*")); len(m) > 0 {
		var stray []string
		for _, f := range m {
			if fi, err := os.Stat(f); err == nil && !fi.IsDir() {
				stray = append(stray, f)
			}
		}
		if len(stray) > 0 {
			st.Warnings = append(st.Warnings, fmt.Sprintf("certificates in %s are not used (%s); use CUSTOM_CA_CERT=/certs/<your-ca>.pem with ./certs:/certs:ro instead", LocalCADir, strings.Join(stray, ", ")))
		}
	}
	sys, err := x509.SystemCertPool()
	if err != nil || sys == nil {
		st.SystemRoots = -1
		st.Errors = append(st.Errors, fmt.Sprintf("system root certificates could not be loaded (%v); install the ca-certificates package", err))
		sys = x509.NewCertPool()
	} else {
		st.SystemRoots = len(sys.Subjects()) //nolint:staticcheck // count is only informative
	}
	pool := sys.Clone()
	seen := map[string]bool{}
	for _, src := range collect(os.Getenv("CUSTOM_CA_CERT"), st) {
		rest := src.data
		found := 0
		for {
			var block *pem.Block
			block, rest = pem.Decode(rest)
			if block == nil {
				break
			}
			if block.Type != "CERTIFICATE" {
				continue
			}
			found++
			c, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				st.Errors = append(st.Errors, fmt.Sprintf("%s: certificate %d is not valid X.509: %v", src.name, found, err))
				continue
			}
			fp := fingerprint(c)
			if seen[fp] {
				continue
			}
			seen[fp] = true
			ci := Cert{Source: src.name, Subject: c.Subject.String(), Issuer: c.Issuer.String(), NotAfter: c.NotAfter.UTC(),
				Expired: time.Now().After(c.NotAfter), IsCA: c.IsCA, SHA256: fp}
			if _, err := c.Verify(x509.VerifyOptions{Roots: sys, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err == nil {
				ci.TrustedBy = "system"
			}
			switch {
			case ci.Expired:
				ci.Problem = "expired on " + c.NotAfter.Format("2006-01-02")
			case !c.IsCA:
				ci.Problem = "not a CA certificate (BasicConstraints CA:FALSE); add the issuing root/intermediate CA instead of the server certificate"
			}
			pool.AddCert(c)
			if ci.TrustedBy == "" {
				ci.TrustedBy = "kyberforge"
			}
			st.Certs = append(st.Certs, ci)
		}
		if found == 0 {
			st.Errors = append(st.Errors, fmt.Sprintf("%s: no PEM \"CERTIFICATE\" blocks found (convert a DER file first: openssl x509 -inform der -in ca.cer -out homelab-root.pem)", src.name))
		}
	}
	sort.SliceStable(st.Certs, func(i, j int) bool { return st.Certs[i].Subject < st.Certs[j].Subject })
	if len(st.Certs) > 0 {
		if t, ok := http.DefaultTransport.(*http.Transport); ok {
			cfg := &tls.Config{MinVersion: tls.VersionTLS12}
			if t.TLSClientConfig != nil {
				cfg = t.TLSClientConfig.Clone()
			}
			cfg.RootCAs = pool
			t.TLSClientConfig = cfg
			st.AddedToTransport = true
		}
	}
	for _, c := range st.Certs {
		attrs := []any{"subject", c.Subject, "source", c.Source, "expires", c.NotAfter.Format("2006-01-02"), "trusted_by", c.TrustedBy}
		if c.Problem != "" {
			log.Warn("custom CA certificate has a problem", append(attrs, "problem", c.Problem)...)
		} else {
			log.Info("custom CA certificate loaded", attrs...)
		}
	}
	for _, e := range st.Errors {
		log.Error("custom CA", "err", e)
	}
	for _, w := range st.Warnings {
		log.Warn("custom CA", "warning", w)
	}
	mu.Lock()
	status = st
	mu.Unlock()
	return *st
}

// Explain appends a fix-it hint to TLS certificate verification errors.
func Explain(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	var ue *url.Error
	if errors.As(err, &ue) {
		msg = ue.Err.Error()
	}
	var (
		unknown  x509.UnknownAuthorityError
		invalid  x509.CertificateInvalidError
		hostname x509.HostnameError
	)
	switch {
	case errors.As(err, &unknown):
		issuer := ""
		if unknown.Cert != nil {
			issuer = " (issued by \"" + unknown.Cert.Issuer.String() + "\")"
		}
		return msg + issuer + " — the server's certificate is signed by a CA this KyberForge doesn't trust. " +
			"Put your root CA in ./certs, mount it with ./certs:/certs:ro and set CUSTOM_CA_CERT=/certs/homelab-root.pem, then restart (Settings → About shows whether it is trusted)."
	case errors.As(err, &invalid):
		switch invalid.Reason {
		case x509.Expired:
			return msg + " — the server's certificate (or a CA in its chain) has expired, or this machine's clock is wrong."
		case x509.NotAuthorizedToSign:
			return msg + " — a certificate in the chain is not a CA; the server must send its full chain."
		}
		return msg + " — the server's certificate chain is invalid."
	case errors.As(err, &hostname):
		return msg + " — the certificate doesn't cover this host name; use a URL with a name listed in the certificate's SANs."
	}
	return msg
}
