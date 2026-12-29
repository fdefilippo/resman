package report

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fdefilippo/resman/internal/tlsconfig"
)

// TestSetupTLS exercises real OpenSSL and files under a temporary root. The
// guest tests cover the actual service account and effective kernel permissions.
func TestSetupTLS(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("OpenSSL is unavailable")
	}
	root := t.TempDir()
	// A host CA profile must not contribute extensions to report certificates.
	profile := filepath.Join(root, "openssl.cnf")
	if err := os.WriteFile(profile, []byte(`[req]
distinguished_name=dn
x509_extensions=host_ca
[dn]
[host_ca]
basicConstraints=critical,CA:TRUE
keyUsage=critical,keyCertSign
`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENSSL_CONF", profile)
	tls := filepath.Join(root, "resman/report/tls")
	legacy := filepath.Join(root, "resman-report/tls")
	for _, dir := range []string{tls, legacy} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	script := `getent() { echo 'resman:x:997:997:service:/:/usr/sbin/nologin'; }
setfacl() { :; }
stat() {
    case "$2" in
        %u) echo 0 ;;
        %u:%h) command stat -c '0:%h' "$3" ;;
        *) command stat "$@" ;;
    esac
}
` + strings.ReplaceAll(readText(t, "setup-tls"), "/etc/resman", `"$1"/resman`)
	setup := func(wantErr string) {
		t.Helper()
		out, err := exec.Command("sh", "-c", script, "setup-tls", root).CombinedOutput()
		if (err != nil) != (wantErr != "") || !strings.Contains(string(out), wantErr) {
			t.Fatalf("setup: %v, want %q, output %s", err, wantErr, out)
		}
	}
	cert, key := filepath.Join(tls, "server.crt"), filepath.Join(tls, "server.key")
	setup("")
	valid := checkReportCertificate(t, cert, key)
	originalCert, originalKey := readText(t, cert), readText(t, key)
	out, err := exec.Command("openssl", "x509", "-in", cert, "-noout", "-text", "-checkend", "30000000").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "3072 bit") || !strings.Contains(string(out), "DNS:localhost") || !strings.Contains(string(out), "127.0.0.1") {
		t.Fatalf("generated certificate: %v, %s", err, out)
	}
	setup("")
	if readText(t, cert) != originalCert || readText(t, key) != originalKey {
		t.Fatal("setup rotated a current certificate")
	}
	// Emulate the 1.1.1k result independently of the test host's OpenSSL version.
	malformed := duplicateConstraints(t, valid)
	for _, tc := range []struct {
		name    string
		managed bool
	}{{"operator duplicate", false}, {"managed duplicate", true}} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(cert, malformed, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := tlsconfig.BuildServer(tlsconfig.ServerOptions{CertFile: cert, KeyFile: key, MinVersion: "1.2"}); err == nil || !strings.Contains(err.Error(), "2.5.29.19") {
				t.Fatalf("expected duplicate constraints in fixture, got %v", err)
			}
			if tc.managed {
				marker := fmt.Sprintf("%x  server.crt\n%x  server.key\n", sha256.Sum256(malformed), sha256.Sum256([]byte(originalKey)))
				if err := os.WriteFile(filepath.Join(tls, ".managed"), []byte(marker), 0600); err != nil {
					t.Fatal(err)
				}
			}
			setup("")
			if readText(t, key) != originalKey {
				t.Fatal("setup rotated the private key")
			}
			if !tc.managed {
				if readText(t, cert) != string(malformed) {
					t.Fatal("setup replaced an unmanaged certificate")
				}
				return
			}
			checkReportCertificate(t, cert, key)
			repaired := readText(t, cert)
			marker := fmt.Sprintf("%x  server.crt\n%x  server.key\n", sha256.Sum256([]byte(repaired)), sha256.Sum256([]byte(originalKey)))
			if readText(t, filepath.Join(tls, ".managed")) != marker {
				t.Fatal("stale renewal marker")
			}
			setup("")
			if readText(t, cert) != repaired {
				t.Fatal("setup repeated the repair")
			}
		})
	}
	// An operator-provided certificate must survive even in its final day.
	if out, err := exec.Command("openssl", "req", "-new", "-x509", "-days", "1", "-key", key, "-subj", "/CN=custom", "-out", cert).CombinedOutput(); err != nil {
		t.Fatalf("custom certificate: %v, %s", err, out)
	}
	custom := readText(t, cert)
	setup("")
	if readText(t, cert) != custom {
		t.Fatal("setup replaced an operator certificate")
	}
	for _, file := range []string{cert, key} {
		if err := os.Rename(file, filepath.Join(legacy, filepath.Base(file))); err != nil {
			t.Fatal(err)
		}
	}
	setup("")
	if readText(t, cert) != custom || readText(t, key) != originalKey {
		t.Fatal("legacy pair was not preserved")
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	setup("incomplete pair")
	if err := os.Symlink(filepath.Join(legacy, "server.key"), key); err != nil {
		t.Fatal(err)
	}
	setup("symbolic link")
}

func checkReportCertificate(t *testing.T, cert, key string) *tls.Config {
	t.Helper()
	cfg, err := tlsconfig.BuildServer(tlsconfig.ServerOptions{CertFile: cert, KeyFile: key, MinVersion: "1.2"})
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(cfg.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if !leaf.BasicConstraintsValid || leaf.IsCA || leaf.KeyUsage&x509.KeyUsageCertSign != 0 ||
		len(leaf.ExtKeyUsage) != 1 || leaf.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Fatal("expected a server certificate with CA:FALSE")
	}
	for _, host := range []string{"localhost", "127.0.0.1", "::1"} {
		if err := leaf.VerifyHostname(host); err != nil {
			t.Error(err)
		}
	}
	return cfg
}

func duplicateConstraints(t *testing.T, cfg *tls.Config) []byte {
	t.Helper()
	pair := cfg.Certificates[0]
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	leaf.ExtraExtensions = []pkix.Extension{
		{Id: []int{2, 5, 29, 19}, Critical: true, Value: []byte{0x30, 3, 1, 1, 0xff}},
		{Id: []int{2, 5, 29, 19}, Critical: true, Value: []byte{0x30, 0}},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, leaf.PublicKey, pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
