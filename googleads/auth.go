// SPDX-License-Identifier: MPL-2.0

package googleads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/impersonate"
)

// Scope is the only OAuth scope of the Google Ads API. There is no read-only one.
const Scope = "https://www.googleapis.com/auth/adwords"

const requestTimeout = 90 * time.Second

// AuthConfig selects how the provider authenticates. With every field empty it
// uses Application Default Credentials.
//
// There is no developer token: Google sunset them on 2026-09-09. The access
// level belongs to the Google Cloud project that owns the service account or
// the OAuth client.
type AuthConfig struct {
	CredentialsFile           string
	ImpersonateServiceAccount string
	AccessToken               string
	// An OAuth client and a refresh token issued to it.
	ClientID     string
	ClientSecret string
	RefreshToken string
}

// AuthError is a failure to obtain credentials or an access token. Google Ads
// was not asked.
type AuthError struct{ Err error }

func (e *AuthError) Error() string { return e.Err.Error() }
func (e *AuthError) Unwrap() error { return e.Err }

// Timeout keeps a timeout recognizable: url.Error asks only the error that it wraps.
func (e *AuthError) Timeout() bool {
	var t net.Error
	return errors.As(e.Err, &t) && t.Timeout()
}

type tokenSource struct{ oauth2.TokenSource }

func (s tokenSource) Token() (*oauth2.Token, error) {
	t, err := s.TokenSource.Token()
	if err != nil {
		return nil, &AuthError{err}
	}
	return t, nil
}

// Validate rejects combinations in which one setting would silently be ignored.
func (a AuthConfig) Validate() error {
	oauthClient := a.ClientID != "" || a.ClientSecret != "" || a.RefreshToken != ""
	if oauthClient && (a.ClientID == "" || a.ClientSecret == "" || a.RefreshToken == "") {
		return errors.New("client_id, client_secret and refresh_token must be set together")
	}
	modes := 0
	for _, set := range []bool{a.CredentialsFile != "", a.ImpersonateServiceAccount != "", a.AccessToken != "", oauthClient} {
		if set {
			modes++
		}
	}
	if modes > 1 {
		return errors.New("only one way to authenticate can be configured: impersonate_service_account, credentials_file, " +
			"access_token, or client_id with client_secret and refresh_token. Check the GOOGLE_ADS_* environment variables too")
	}
	return nil
}

func (a AuthConfig) httpClient(ctx context.Context) (*http.Client, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	// The context of the Configure RPC ends before the first resource RPC, and
	// tokens are refreshed later than that.
	ctx = context.WithValue(context.WithoutCancel(ctx), oauth2.HTTPClient, &http.Client{Timeout: requestTimeout})

	var ts oauth2.TokenSource
	switch {
	case a.AccessToken != "":
		ts = oauth2.StaticTokenSource(&oauth2.Token{AccessToken: a.AccessToken})

	case a.RefreshToken != "":
		cfg := oauth2.Config{ClientID: a.ClientID, ClientSecret: a.ClientSecret, Endpoint: google.Endpoint}
		ts = cfg.TokenSource(ctx, &oauth2.Token{RefreshToken: a.RefreshToken})

	case a.CredentialsFile != "":
		data, err := os.ReadFile(a.CredentialsFile)
		if err != nil {
			return nil, &AuthError{fmt.Errorf("cannot read credentials_file: %w", err)}
		}
		var kind struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(data, &kind) != nil || kind.Type != "service_account" {
			return nil, &AuthError{errors.New("credentials_file must contain a service account key; " +
				"use Application Default Credentials for other credential types")}
		}
		cfg, err := google.JWTConfigFromJSON(data, Scope)
		if err != nil {
			return nil, &AuthError{errors.New("credentials_file holds an invalid service account key")}
		}
		// The key file names the server that receives the signed assertion.
		if cfg.TokenURL != "https://oauth2.googleapis.com/token" && cfg.TokenURL != "https://accounts.google.com/o/oauth2/token" {
			return nil, &AuthError{errors.New("credentials_file names an unexpected token_uri")}
		}
		ts = cfg.TokenSource(ctx)

	case a.ImpersonateServiceAccount != "":
		var err error
		ts, err = impersonate.CredentialsTokenSource(ctx, impersonate.CredentialsConfig{
			TargetPrincipal: a.ImpersonateServiceAccount,
			Scopes:          []string{Scope},
		})
		if err != nil {
			return nil, &AuthError{fmt.Errorf("cannot impersonate %s: %w", a.ImpersonateServiceAccount, err)}
		}

	default:
		creds, err := google.FindDefaultCredentials(ctx, Scope)
		if err != nil {
			return nil, &AuthError{errors.New("no Application Default Credentials found; run `gcloud auth application-default login` " +
				"with your own OAuth client, or configure impersonate_service_account, credentials_file, access_token, " +
				"or client_id with client_secret and refresh_token")}
		}
		ts = creds.TokenSource
	}
	return &http.Client{
		Transport: &oauth2.Transport{Source: tokenSource{oauth2.ReuseTokenSource(nil, ts)}},
		Timeout:   requestTimeout,
	}, nil
}
