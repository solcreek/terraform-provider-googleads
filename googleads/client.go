// SPDX-License-Identifier: MPL-2.0

// Package googleads is a small client for the REST interface of the Google Ads
// API. Google publishes no Go client for it. The package owns retries, the order
// of writes, the batching of reads and error messages.
//
// Other programs may import it. Its API can change in any release before v1.
package googleads

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/oauth2"
)

// Version is the version of the Google Ads API. Google shuts down v26 in
// November 2027 (timetable read on 2027-01-01).
const Version = "v26"

const defaultEndpoint = "https://googleads.googleapis.com"

// Object is a JSON object of the API, with names in lowerCamelCase.
type Object = map[string]any

// Config configures a Client.
type Config struct {
	Auth AuthConfig
	// CustomerID is the account used where a resource names none.
	CustomerID string
	// LoginCustomerID is the manager account through which the credentials have
	// access.
	LoginCustomerID string
	// ReadOnly refuses every write.
	ReadOnly  bool
	UserAgent string
}

// Client calls the Google Ads API. It is safe for concurrent use.
type Client struct {
	cfg      Config
	http     *http.Client
	endpoint string
	retries  int
	wait     func(context.Context, time.Duration) error

	// Concurrent writes to one account can fail with CONCURRENT_MODIFICATION,
	// so they are sent one at a time.
	writesMu sync.Mutex
	writes   map[string]chan struct{}

	reads batcher
}

// New returns a client. It does not call Google: missing access shows up at the
// first request.
func New(ctx context.Context, cfg Config) (*Client, error) {
	h, err := cfg.Auth.httpClient(ctx)
	if err != nil {
		return nil, err
	}
	return newClient(cfg, h, defaultEndpoint), nil
}

// NewForTesting returns a client for an API served at endpoint, without
// authentication or waiting between retries.
func NewForTesting(_ context.Context, cfg Config, endpoint string) (*Client, error) {
	c := newClient(cfg, http.DefaultClient, endpoint)
	c.wait = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	return c, nil
}

func newClient(cfg Config, h *http.Client, endpoint string) *Client {
	return &Client{
		cfg:      cfg,
		http:     h,
		endpoint: endpoint,
		retries:  6,
		wait:     sleep,
		writes:   map[string]chan struct{}{},
		reads:    batcher{window: 25 * time.Millisecond, pending: map[batchKey]*batch{}},
	}
}

// CustomerID returns the account used where a resource names none. It may be empty.
func (c *Client) CustomerID() string { return c.cfg.CustomerID }

type callKind int

const (
	// Reads and idempotent writes are repeated after any transient error.
	read callKind = iota
	idempotent
	// A create is repeated only when Google certainly refused it: after a 5xx or
	// a network error it may have taken effect.
	create
	// The same for a request with several changes.
	together
)

func (c *Client) call(ctx context.Context, kind callKind, method, path string, in, out any) error {
	if kind != read && c.cfg.ReadOnly {
		return ErrReadOnly
	}
	var payload []byte
	if in != nil {
		var err error
		if payload, err = json.Marshal(in); err != nil {
			return fmt.Errorf("cannot encode the request: %w", err)
		}
	}
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		body, f := c.send(ctx, method, path, payload)
		if f == nil {
			if out == nil {
				return nil
			}
			dec := json.NewDecoder(bytes.NewReader(body))
			dec.UseNumber()
			if err := dec.Decode(out); err != nil {
				return unsure(kind, fmt.Errorf("cannot decode the answer of Google Ads: %w", err))
			}
			return nil
		}
		again := f.refused || (f.transient && kind != create && kind != together)
		if ctx.Err() != nil || !again || attempt >= c.retries || f.after > maxWait {
			err := f.err
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			if f.open {
				return unsure(kind, err)
			}
			return err
		}
		delay := time.Duration(1<<attempt)*time.Second + rand.N(time.Second)
		if err := c.wait(ctx, min(max(delay, f.after), maxWait)); err != nil {
			return err
		}
	}
}

// unsure adds to the error of a request that was sent, and may have taken effect,
// what to do before sending it again.
func unsure(kind callKind, err error) error {
	switch kind {
	case create:
		return fmt.Errorf("%w\n\nThe object may have been created anyway. Look for it in Google Ads, and import it if it is there, "+
			"before applying again", err)
	case together:
		return fmt.Errorf("%w\n\nGoogle Ads may have made the changes anyway. Look for them there before sending them again", err)
	}
	return err
}

func (c *Client) send(ctx context.Context, method, path string, payload []byte) ([]byte, *failure) {
	// Without a connection, or without credentials for it, nothing was sent.
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint+"/"+Version+"/"+path, bytes.NewReader(payload))
	if err != nil {
		return nil, &failure{err: err}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.cfg.UserAgent)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.cfg.LoginCustomerID != "" {
		req.Header.Set("login-customer-id", c.cfg.LoginCustomerID)
	}
	resp, err := c.http.Do(req)
	var body []byte
	if err == nil {
		body, err = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}
	if err != nil {
		f := transportFailure(err)
		refusal := resp != nil && resp.StatusCode >= 400 && resp.StatusCode < 500
		f.open = connected.Load() && !refusal
		return nil, f
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		f := classify(resp.StatusCode, resp.Header, body)
		return nil, &f
	}
	return body, nil
}

func transportFailure(err error) *failure {
	var token *oauth2.RetrieveError
	if errors.As(err, &token) {
		s := "Google refused to issue an access token"
		if token.ErrorCode != "" {
			s += " (" + token.ErrorCode + ")"
		}
		if token.ErrorDescription != "" {
			s += ": " + token.ErrorDescription
		}
		return &failure{err: &AuthError{errors.New(s)}}
	}
	// A network error, or one from the credentials. Only the former may pass.
	var network net.Error
	var op *net.OpError
	return &failure{
		err: fmt.Errorf("request to Google Ads failed: %w", err),
		transient: errors.As(err, &op) || (errors.As(err, &network) && network.Timeout()) ||
			errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF),
	}
}

// Create creates an object in a collection of an account, such as `campaigns`,
// and returns its resource name.
func (c *Client) Create(ctx context.Context, customer, collection string, object Object) (string, error) {
	return c.mutate(ctx, create, customer, collection, Object{"create": object})
}

// Update changes the fields of an object that mask names, in snake_case. A field
// in mask without a value in object is cleared.
func (c *Client) Update(ctx context.Context, name string, object Object, mask []string) error {
	customer, collection, _, err := SplitName(name)
	if err != nil {
		return err
	}
	object["resourceName"] = name
	_, err = c.mutate(ctx, idempotent, customer, collection, Object{"update": object, "updateMask": strings.Join(mask, ",")})
	return err
}

// Remove removes an object. One that does not exist any more is no error.
func (c *Client) Remove(ctx context.Context, name string) error {
	customer, collection, _, err := SplitName(name)
	if err != nil {
		return err
	}
	_, err = c.mutate(ctx, idempotent, customer, collection, Object{"remove": name})
	if IsGone(err) {
		return nil
	}
	return err
}

func (c *Client) mutate(ctx context.Context, kind callKind, customer, collection string, operation Object) (string, error) {
	unlock, err := c.lockWrites(ctx, customer)
	if err != nil {
		return "", err
	}
	defer unlock()
	var out struct {
		Results []struct {
			ResourceName string `json:"resourceName"`
		} `json:"results"`
	}
	path := fmt.Sprintf("customers/%s/%s:mutate", customer, collection)
	if err := c.call(ctx, kind, http.MethodPost, path, Object{"operations": []Object{operation}}, &out); err != nil {
		return "", err
	}
	if len(out.Results) != 1 || out.Results[0].ResourceName == "" {
		return "", unsure(kind, errors.New("the answer of Google Ads names no changed object"))
	}
	return out.Results[0].ResourceName, nil
}

// MutateTogether sends changes to objects of several kinds in one request, each
// named by its kind: {"campaignOperation": {"create": {…}}}. Google makes all of
// them or none. A new object refers to another one of the same request by a
// resource name with a negative ID, such as customers/1/campaigns/-2. The result
// has the resource names, in the order of the operations.
//
// With validateOnly, Google checks the request and changes nothing. A read-only
// client may do that too. There are no resource names then.
func (c *Client) MutateTogether(ctx context.Context, customer string, operations []Object, validateOnly bool) ([]string, error) {
	kind, request := together, Object{"mutateOperations": operations}
	if validateOnly {
		kind, request["validateOnly"] = read, true
	}
	unlock, err := c.lockWrites(ctx, customer)
	if err != nil {
		return nil, err
	}
	defer unlock()
	var out struct {
		Responses []map[string]struct {
			ResourceName string `json:"resourceName"`
		} `json:"mutateOperationResponses"`
	}
	path := fmt.Sprintf("customers/%s/googleAds:mutate", customer)
	if err := c.call(ctx, kind, http.MethodPost, path, request, &out); err != nil || validateOnly {
		return nil, err
	}
	names := make([]string, 0, len(operations))
	for _, response := range out.Responses {
		for _, result := range response {
			names = append(names, result.ResourceName)
		}
	}
	if len(names) != len(operations) || slices.Contains(names, "") {
		return nil, unsure(kind, fmt.Errorf("the answer of Google Ads names %d changed objects, and %d were sent", len(names), len(operations)))
	}
	return names, nil
}

func (c *Client) lockWrites(ctx context.Context, customer string) (func(), error) {
	c.writesMu.Lock()
	lock := c.writes[customer]
	if lock == nil {
		lock = make(chan struct{}, 1)
		c.writes[customer] = lock
	}
	c.writesMu.Unlock()
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// AccessibleCustomers returns the IDs of the accounts that the credentials have
// direct access to.
func (c *Client) AccessibleCustomers(ctx context.Context) ([]string, error) {
	var out struct {
		ResourceNames []string `json:"resourceNames"`
	}
	if err := c.call(ctx, read, http.MethodGet, "customers:listAccessibleCustomers", nil, &out); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(out.ResourceNames))
	for _, name := range out.ResourceNames {
		ids = append(ids, strings.TrimPrefix(name, "customers/"))
	}
	return ids, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
