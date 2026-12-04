package sheets

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io/fs"
	"testing"
)

func TestRedactHidesEverySecret(t *testing.T) {
	base := errors.New("token a-secret and r-secret, again a-secret")

	err := redact(base, "a-secret", "", "r-secret")
	if err.Error() != "token [redacted] and [redacted], again [redacted]" {
		t.Errorf("got %q", err)
	}
	if !errors.Is(err, base) {
		t.Error("the error doesn't unwrap")
	}

	if redact(base, "", "") != base {
		t.Error("an error without secrets was wrapped")
	}
	if redact(nil, "secret") != nil {
		t.Error("nil became an error")
	}
}

func TestBothPrivateKeyEncodingsAreValid(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}

	if !validPrivateKey(string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))) {
		t.Error("PKCS #8 is refused")
	}
	if !validPrivateKey(string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))) {
		t.Error("PKCS #1 is refused")
	}
	if validPrivateKey("") {
		t.Error("an empty key is valid")
	}
}

func TestReadKeyTakesJSONOrAPath(t *testing.T) {
	key, err := readKey("  {\"type\": \"x\"}\n", "/nowhere")
	if err != nil || string(key) != `{"type": "x"}` {
		t.Errorf("got %q, %v", key, err)
	}

	_, err = readKey("missing.json", t.TempDir())
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("got %v", err)
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		t.Errorf("the error names the path: %v", err)
	}
}
