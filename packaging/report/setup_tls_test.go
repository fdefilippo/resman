package report

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestSetupTLS exercises real OpenSSL and files under a temporary root. The
// guest tests cover the actual service account and effective kernel permissions.
func TestSetupTLS(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("OpenSSL is unavailable")
	}
	root := t.TempDir()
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
	originalCert, originalKey := readText(t, cert), readText(t, key)
	out, err := exec.Command("openssl", "x509", "-in", cert, "-noout", "-text", "-checkend", "30000000").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "3072 bit") || !strings.Contains(string(out), "DNS:localhost") || !strings.Contains(string(out), "127.0.0.1") {
		t.Fatalf("generated certificate: %v, %s", err, out)
	}
	setup("")
	if readText(t, cert) != originalCert || readText(t, key) != originalKey {
		t.Fatal("setup rotated a current certificate")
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
