// SPDX-License-Identifier: MPL-2.0

package googleads

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

// serveGoogle sends every connection of the default transport to a local server:
// Google's authentication libraries have no setting for another one. A test that
// uses it does not run in parallel.
func serveGoogle(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	original := http.DefaultTransport
	t.Cleanup(func() {
		http.DefaultTransport = original
		srv.Close()
	})
	http.DefaultTransport = &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, srv.Listener.Addr().String())
		},
		// The certificate of the test server is for example.com.
		TLSClientConfig: &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs, ServerName: "example.com"},
	}
	name := filepath.Join(t.TempDir(), "adc.json")
	if err := os.WriteFile(name, []byte(`{"type":"authorized_user","client_id":"id","client_secret":"x","refresh_token":"made-up"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", name)
	return srv
}

func TestKeyFileAuthErrors(t *testing.T) {
	t.Parallel()
	file := func(body string) string {
		name := filepath.Join(t.TempDir(), "key.json")
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return name
	}
	for text, name := range map[string]string{
		"cannot read credentials_file":   filepath.Join(t.TempDir(), "missing"),
		"must contain a service account": file(`{"type":"authorized_user"}`),
		"invalid service account key":    file(`{"type":"service_account","client_email":1}`),
		"unexpected token_uri":           writeKey(t, "https://example.com/token"),
	} {
		_, err := New(t.Context(), Config{Auth: AuthConfig{CredentialsFile: name}})
		var auth *AuthError
		if !errors.As(err, &auth) || !strings.Contains(err.Error(), text) {
			t.Errorf("%s: unexpected error: %v", text, err)
		}
	}
}

func TestMissingDefaultCredentials(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "missing"))
	_, err := New(t.Context(), Config{})
	var auth *AuthError
	if !errors.As(err, &auth) || !strings.Contains(err.Error(), "no Application Default Credentials") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestTokenAuthErrors(t *testing.T) {
	const account = "ads@example.iam.gserviceaccount.com"
	refuseOwn := true
	srv := serveGoogle(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Host == "iamcredentials.googleapis.com":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "denied")
		case r.Host == "oauth2.googleapis.com" && !refuseOwn:
			_, _ = io.WriteString(w, `{"access_token":"own","token_type":"Bearer","expires_in":3600}`)
		case r.Host == "oauth2.googleapis.com":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"Bad Request"}`)
		default:
			t.Errorf("unexpected request to %s%s", r.Host, r.URL.Path)
		}
	})
	search := func(cfg AuthConfig) (waits int, err error) {
		c, err := New(t.Context(), Config{Auth: cfg})
		if err != nil {
			t.Fatal(err)
		}
		c.wait = func(context.Context, time.Duration) error { waits++; return nil }
		_, err = c.Search(t.Context(), "1", "q")
		return waits, err
	}
	check := func(name string, cfg AuthConfig, text string, isAuth bool, retries int) {
		t.Helper()
		waits, err := search(cfg)
		var auth *AuthError
		if err == nil || errors.As(err, &auth) != isAuth || !strings.Contains(err.Error(), text) || waits != retries {
			t.Errorf("%s: %d retries, unexpected error: %v", name, waits, err)
		}
	}
	check("refused token", AuthConfig{}, "Google refused to issue an access token (invalid_grant): Bad Request", true, 0)
	refuseOwn = false
	check("refused impersonation", AuthConfig{ImpersonateServiceAccount: account}, "impersonate: status code 403: denied", true, 0)
	srv.Close()
	check("no network", AuthConfig{AccessToken: "x"}, "request to Google Ads failed", false, 6)
	check("no network for the token", AuthConfig{}, "request to Google Ads failed", true, 6)
}

// A timeout while Google issues the token passes like any other: reads are sent again.
func TestTokenTimeout(t *testing.T) {
	serveGoogle(t, func(_ http.ResponseWriter, r *http.Request) {
		// The server notices that the client has left only once it has read the body.
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	})
	http.DefaultTransport.(*http.Transport).ResponseHeaderTimeout = 20 * time.Millisecond
	c, err := New(t.Context(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	waits := 0
	c.wait = func(context.Context, time.Duration) error { waits++; return nil }
	_, err = c.Search(t.Context(), "1", "q")
	var auth *AuthError
	if !errors.As(err, &auth) || waits != 6 {
		t.Errorf("%d retries, unexpected error: %v", waits, err)
	}
}

func TestDefaultCredentials(t *testing.T) {
	const account = "ads@example.iam.gserviceaccount.com"
	serveGoogle(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		answer := map[string]any{}
		switch r.Host + r.URL.Path {
		case "oauth2.googleapis.com/token":
			if !strings.Contains(string(body), "refresh_token=made-up") {
				t.Errorf("unexpected token request: %s", body)
			}
			answer = map[string]any{"access_token": "own", "token_type": "Bearer", "expires_in": 3600}
		case "iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/" + account + ":generateAccessToken":
			if r.Header.Get("Authorization") != "Bearer own" || !strings.Contains(string(body), Scope) {
				t.Errorf("unexpected impersonation request: %v %s", r.Header, body)
			}
			answer = map[string]any{"accessToken": "impersonated", "expireTime": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
		case "googleads.googleapis.com/":
			answer["token"] = r.Header.Get("Authorization")
		default:
			t.Errorf("unexpected request to %s%s", r.Host, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	})

	for want, cfg := range map[string]AuthConfig{"Bearer own": {}, "Bearer impersonated": {ImpersonateServiceAccount: account}} {
		// Terraform ends the context of Configure before it uses the client.
		ctx, cancel := context.WithCancel(t.Context())
		h, err := cfg.httpClient(ctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		resp, err := h.Get("https://googleads.googleapis.com/")
		if err != nil {
			t.Errorf("%s: %v", want, err)
			continue
		}
		var got struct{ Token string }
		err = json.NewDecoder(resp.Body).Decode(&got)
		_ = resp.Body.Close()
		if err != nil || got.Token != want {
			t.Errorf("sent %q, expected %q (%v)", got.Token, want, err)
		}
	}
}
