// SPDX-License-Identifier: MPL-2.0

package googleads

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuthConfigValidate(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cfg   AuthConfig
		valid bool
	}{
		"default credentials": {AuthConfig{}, true},
		"token":               {AuthConfig{AccessToken: "x"}, true},
		"key":                 {AuthConfig{CredentialsFile: "x"}, true},
		"impersonation":       {AuthConfig{ImpersonateServiceAccount: "x"}, true},
		"refresh token":       {AuthConfig{ClientID: "a", ClientSecret: "b", RefreshToken: "c"}, true},
		"half a client":       {AuthConfig{ClientID: "a", RefreshToken: "c"}, false},
		"two kinds":           {AuthConfig{AccessToken: "x", CredentialsFile: "y"}, false},
	} {
		if err := tc.cfg.Validate(); (err == nil) != tc.valid {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// writeKey writes a service account key that is made up for the test.
func writeKey(t *testing.T, tokenURI string) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{
		"type": "service_account", "client_email": "ads@example.iam.gserviceaccount.com", "token_uri": tokenURI,
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(t.TempDir(), "key.json")
	if err := os.WriteFile(name, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestHTTPClient(t *testing.T) {
	t.Parallel()
	if _, err := (AuthConfig{CredentialsFile: writeKey(t, "https://oauth2.googleapis.com/token")}).httpClient(t.Context()); err != nil {
		t.Error(err)
	}
	// A key must not send its signed assertion to somebody else.
	if _, err := (AuthConfig{CredentialsFile: writeKey(t, "https://example.com/token")}).httpClient(t.Context()); err == nil || !strings.Contains(err.Error(), "token_uri") {
		t.Errorf("unexpected error: %v", err)
	}
	if _, err := (AuthConfig{CredentialsFile: filepath.Join(t.TempDir(), "missing")}).httpClient(t.Context()); err == nil {
		t.Error("expected an error for a missing file")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Header.Get("Authorization")))
	}))
	defer srv.Close()
	h, err := (AuthConfig{AccessToken: "secret"}).httpClient(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	resp, err := h.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body := make([]byte, 100)
	if n, _ := resp.Body.Read(body); string(body[:n]) != "Bearer secret" {
		t.Errorf("sent %q", body[:n])
	}
}
