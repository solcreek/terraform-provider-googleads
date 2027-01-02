// SPDX-License-Identifier: MPL-2.0

package googleads

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

type reply struct {
	status int
	body   string
	header http.Header
}

const ok = `{"results":[{"resourceName":"customers/1/campaigns/2"}]}`

func failureBody(code, details string) string {
	group, name, _ := strings.Cut(code, ".")
	return fmt.Sprintf(`{"error":{"code":400,"message":"Request contains an invalid argument.","status":"INVALID_ARGUMENT","details":[{
		"@type":"type.googleapis.com/google.ads.googleads.v26.errors.GoogleAdsFailure","requestId":"abc",
		"errors":[{"errorCode":{%q:%q},"message":"It failed.",%s "location":{"fieldPathElements":[
			{"fieldName":"operations","index":0},{"fieldName":"create"},{"fieldName":"ad"},{"fieldName":"headlines","index":2}]}}]}]}}`, group, name, details)
}

// scripted serves the replies in turn, the last one for ever, and returns a
// client and the number of requests.
func scripted(t *testing.T, cfg Config, replies ...reply) (*Client, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r := replies[min(int(n.Add(1)), len(replies))-1]
		for k, v := range r.header {
			w.Header()[k] = v
		}
		w.WriteHeader(r.status)
		_, _ = io.WriteString(w, r.body)
	}))
	t.Cleanup(srv.Close)
	c, err := NewForTesting(t.Context(), cfg, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return c, &n
}

func TestRetries(t *testing.T) {
	t.Parallel()
	good := reply{status: 200, body: ok}
	bad := func(status int, code string) reply { return reply{status: status, body: failureBody(code, "")} }
	longDelay := reply{status: 429, body: failureBody("quotaError.RESOURCE_TEMPORARILY_EXHAUSTED", `"details":{"quotaErrorDetails":{"retryDelay":"3600s"}},`)}
	for name, tc := range map[string]struct {
		first          reply
		creates, other int32 // requests for a create, and for a read or an update
	}{
		"unavailable":             {reply{status: 503}, 1, 2},
		"transient":               {bad(500, "internalError.TRANSIENT_ERROR"), 1, 2},
		"rate limit":              {bad(429, "quotaError.RESOURCE_TEMPORARILY_EXHAUSTED"), 2, 2},
		"concurrent modification": {bad(400, "databaseError.CONCURRENT_MODIFICATION"), 2, 2},
		"daily quota":             {bad(429, "quotaError.RESOURCE_EXHAUSTED"), 1, 1},
		"long delay":              {longDelay, 1, 1},
		"invalid":                 {bad(400, "fieldError.REQUIRED"), 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for kind, call := range map[string]func(*Client) error{
				"create": func(c *Client) error {
					_, err := c.Create(t.Context(), "1", "campaigns", Object{})
					return err
				},
				"together": func(c *Client) error {
					_, err := c.MutateTogether(t.Context(), "1", nil, false)
					return err
				},
				"check": func(c *Client) error {
					_, err := c.MutateTogether(t.Context(), "1", nil, true)
					return err
				},
				"update": func(c *Client) error {
					return c.Update(t.Context(), "customers/1/campaigns/2", Object{"name": "x"}, []string{"name"})
				},
				"search": func(c *Client) error {
					_, err := c.Search(t.Context(), "1", "SELECT customer.id FROM customer")
					return err
				},
			} {
				want := tc.other
				if kind == "create" || kind == "together" {
					want = tc.creates
				}
				c, n := scripted(t, Config{}, tc.first, good)
				if err := call(c); (err == nil) != (want == 2) {
					t.Errorf("%s: unexpected result: %v", kind, err)
				}
				if n.Load() != want {
					t.Errorf("%s: %d requests, expected %d", kind, n.Load(), want)
				}
			}
		})
	}
	t.Run("gives up", func(t *testing.T) {
		t.Parallel()
		c, n := scripted(t, Config{}, reply{status: 503})
		if err := c.Remove(t.Context(), "customers/1/campaigns/2"); err == nil || n.Load() != 7 {
			t.Errorf("%d requests, error %v", n.Load(), err)
		}
	})
}

// TestAmbiguousCreate: after a failure inside Google the object may exist.
func TestAmbiguousCreate(t *testing.T) {
	t.Parallel()
	for _, r := range []reply{{status: 502}, {status: 400, body: failureBody("internalError.TRANSIENT_ERROR", "")}} {
		c, _ := scripted(t, Config{}, r)
		if _, err := c.Create(t.Context(), "1", "campaigns", Object{}); err == nil || !strings.Contains(err.Error(), "may have been created") {
			t.Errorf("unexpected error: %v", err)
		}
	}
	c, _ := scripted(t, Config{}, reply{status: 400, body: failureBody("fieldError.REQUIRED", "")})
	if _, err := c.Create(t.Context(), "1", "campaigns", Object{}); err == nil || strings.Contains(err.Error(), "may have been created") {
		t.Errorf("unexpected error: %v", err)
	}
	for validateOnly, want := range map[bool]bool{false: true, true: false} {
		c, _ = scripted(t, Config{}, reply{status: 502})
		if _, err := c.MutateTogether(t.Context(), "1", nil, validateOnly); err == nil || strings.Contains(err.Error(), "may have made the changes") != want {
			t.Errorf("validateOnly %v: unexpected error: %v", validateOnly, err)
		}
	}
}

// TestUnsureChange: a request that reached Google and has no readable answer may
// have taken effect. One that was never sent, or changes nothing, has not.
func TestUnsureChange(t *testing.T) {
	t.Parallel()
	const warning = "anyway. Look for "
	calls := map[string]func(context.Context, *Client) error{
		"create": func(ctx context.Context, c *Client) error {
			_, err := c.Create(ctx, "1", "campaigns", Object{})
			return err
		},
		"together": func(ctx context.Context, c *Client) error {
			_, err := c.MutateTogether(ctx, "1", []Object{{}}, false)
			return err
		},
		"update": func(ctx context.Context, c *Client) error {
			return c.Update(ctx, "customers/1/campaigns/2", Object{}, nil)
		},
		"check": func(ctx context.Context, c *Client) error {
			_, err := c.MutateTogether(ctx, "1", []Object{{}}, true)
			return err
		},
	}
	for name, call := range calls {
		want := name == "create" || name == "together"
		for answer, readable := range map[string]bool{`{"results":`: false, `{}`: true} {
			c, _ := scripted(t, Config{}, reply{status: 200, body: answer})
			err := call(t.Context(), c)
			if name == "check" && readable {
				if err != nil {
					t.Errorf("%s, %s: %v", name, answer, err)
				}
				continue
			}
			if err == nil || strings.Contains(err.Error(), warning) != want {
				t.Errorf("%s, %s: %v", name, answer, err)
			}
		}

		ctx, cancel := context.WithCancel(t.Context())
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			cancel()
			<-r.Context().Done()
		}))
		t.Cleanup(srv.Close)
		c, err := NewForTesting(t.Context(), Config{}, srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		if err := call(ctx, c); !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), warning) != want {
			t.Errorf("%s, canceled after it was sent: %v", name, err)
		}
		if err := call(ctx, c); !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), warning) {
			t.Errorf("%s, canceled before: %v", name, err)
		}
	}
}

// TestUnsureTransport: what counts is whether the request left, not whether the
// error is one that passes by itself.
func TestUnsureTransport(t *testing.T) {
	t.Parallel()
	brokenAnswer := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			var b bytes.Buffer
			z := gzip.NewWriter(&b)
			_, _ = io.WriteString(z, ok)
			_ = z.Close()
			b.Bytes()[b.Len()-8] ^= 1 // the checksum
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(status)
			_, _ = w.Write(b.Bytes())
		}
	}
	abort := func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
	signIn := func(f tokenFunc) *http.Client {
		return &http.Client{Transport: &oauth2.Transport{Source: tokenSource{f}}}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	timeLimit := &net.OpError{Op: "dial", Err: context.DeadlineExceeded}
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc // nil: nothing listens
		client  *http.Client     // nil: one without authentication
		want    bool
	}{
		{name: "unreadable answer", handler: brokenAnswer(200), want: true},
		{name: "unreadable 5xx", handler: brokenAnswer(502), want: true},
		{name: "unreadable refusal", handler: brokenAnswer(400)},
		{name: "interrupted, HTTP/2", handler: abort, want: true},
		{name: "no connection"},
		{name: "no token in time", handler: abort, client: signIn(func() (*oauth2.Token, error) { return nil, timeLimit })},
		// The last one: it ends the context of all.
		{name: "canceled at the sign-in", handler: abort, client: signIn(func() (*oauth2.Token, error) {
			cancel()
			return nil, timeLimit
		})},
	} {
		srv := httptest.NewUnstartedServer(tc.handler)
		srv.EnableHTTP2 = true
		srv.StartTLS()
		t.Cleanup(srv.Close)
		h := srv.Client()
		if tc.client != nil {
			h = tc.client
		}
		if tc.handler == nil {
			srv.Close()
		}
		c := newClient(Config{}, h, srv.URL)
		_, create := c.Create(ctx, "1", "campaigns", Object{})
		if create == nil || strings.Contains(create.Error(), "may have been created anyway") != tc.want {
			t.Errorf("%s, create: %v", tc.name, create)
		}
		if ctx.Err() != nil {
			if !errors.Is(create, context.Canceled) {
				t.Errorf("%s: %v", tc.name, create)
			}
			return
		}
		_, together := c.MutateTogether(ctx, "1", []Object{{}}, false)
		if together == nil || strings.Contains(together.Error(), "may have made the changes anyway") != tc.want {
			t.Errorf("%s, together: %v", tc.name, together)
		}
	}
}

type tokenFunc func() (*oauth2.Token, error)

func (f tokenFunc) Token() (*oauth2.Token, error) { return f() }

func TestErrorText(t *testing.T) {
	t.Parallel()
	c, _ := scripted(t, Config{}, reply{status: 400, body: failureBody("policyFindingError.POLICY_FINDING",
		`"trigger":{"stringValue":"cheap pills"},"details":{"policyFindingDetails":{"policyTopicEntries":[{"topic":"HEALTH"}]}},`)})
	_, err := c.Create(t.Context(), "1", "adGroupAds", Object{})
	want := "Google Ads answered HTTP 400 (INVALID_ARGUMENT)\n" +
		"- `ad.headlines[2]`: It failed. Value: \"cheap pills\". Policy topics: HEALTH. (policyFindingError.POLICY_FINDING)\n\nRequest ID: abc"
	if err == nil || err.Error() != want {
		t.Errorf("got:\n%v\nexpected:\n%s", err, want)
	}
	var api *APIError
	if !errors.As(err, &api) || api.Details[0].Code != "policyFindingError.POLICY_FINDING" {
		t.Errorf("unexpected error: %#v", err)
	}
	for code, hint := range map[string]string{
		"authorizationError.CLOUD_PROJECT_NOT_APPROVED_FOR_PRODUCTION": "Apply for Explorer access",
		"authorizationError.DEVELOPER_TOKEN_NOT_APPROVED":              "Apply for Basic access",
		"authorizationError.USER_PERMISSION_DENIED":                    "login_customer_id",
		"authenticationError.NOT_ADS_USER":                             "Access and security",
		"quotaError.RESOURCE_EXHAUSTED":                                "daily operations",
	} {
		c, _ := scripted(t, Config{}, reply{status: 403, body: failureBody(code, "")})
		if _, err := c.AccessibleCustomers(t.Context()); err == nil || !strings.Contains(err.Error(), hint) {
			t.Errorf("%s: no hint in %v", code, err)
		}
	}
	// A page of HTML from a proxy is no reason to fail in another way.
	c, _ = scripted(t, Config{}, reply{status: 404, body: "<html>"})
	if _, err := c.AccessibleCustomers(t.Context()); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestRemoveOfGoneObject(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"mutateError.RESOURCE_NOT_FOUND", "contextError.OPERATION_NOT_PERMITTED_FOR_REMOVED_RESOURCE"} {
		c, _ := scripted(t, Config{}, reply{status: 400, body: failureBody(code, "")})
		if err := c.Remove(t.Context(), "customers/1/campaigns/2"); err != nil {
			t.Errorf("%s: %v", code, err)
		}
	}
	c, _ := scripted(t, Config{}, reply{status: 400, body: failureBody("campaignBudgetError.CAMPAIGN_BUDGET_IN_USE", "")})
	if err := c.Remove(t.Context(), "customers/1/campaignBudgets/2"); err == nil {
		t.Error("expected an error")
	}
}

func TestReadOnly(t *testing.T) {
	t.Parallel()
	c, n := scripted(t, Config{ReadOnly: true}, reply{status: 200, body: ok})
	_, create := c.Create(t.Context(), "1", "campaigns", Object{})
	update := c.Update(t.Context(), "customers/1/campaigns/2", Object{}, []string{"name"})
	remove := c.Remove(t.Context(), "customers/1/campaigns/2")
	_, together := c.MutateTogether(t.Context(), "1", nil, false)
	for _, err := range []error{create, update, remove, together} {
		if !errors.Is(err, ErrReadOnly) {
			t.Errorf("unexpected error: %v", err)
		}
	}
	if n.Load() != 0 {
		t.Errorf("sent %d requests", n.Load())
	}
	if _, err := c.Search(t.Context(), "1", "q"); err != nil {
		t.Errorf("a read failed: %v", err)
	}
	if _, err := c.MutateTogether(t.Context(), "1", nil, true); err != nil {
		t.Errorf("a check failed: %v", err)
	}
	if _, err := c.GenerateRecommendations(t.Context(), "1", Object{}); err != nil {
		t.Errorf("a suggestion failed: %v", err)
	}
	if _, err := c.GenerateKeywordIdeas(t.Context(), "1", nil); err != nil {
		t.Errorf("keyword ideas failed: %v", err)
	}
}

// TestRequests checks the requests themselves, and the paging of results.
func TestRequests(t *testing.T) {
	t.Parallel()
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.Path+" "+string(body))
		if r.Header.Get("login-customer-id") != "9" || r.Header.Get("User-Agent") != "test" || r.Header.Get("developer-token") != "" {
			t.Errorf("unexpected headers: %v", r.Header)
		}
		switch {
		case strings.HasSuffix(r.URL.Path, ":generateKeywordIdeas") && !strings.Contains(string(body), "pageToken"):
			_, _ = io.WriteString(w, `{"results":[{"text":"shoes","keywordIdeaMetrics":{"avgMonthlySearches":"90"}}],"nextPageToken":"more"}`)
		case strings.HasSuffix(r.URL.Path, ":generateKeywordIdeas"):
			_, _ = io.WriteString(w, `{"results":[{"text":"boots"}]}`)
		case strings.HasSuffix(r.URL.Path, ":generateKeywordHistoricalMetrics"):
			_, _ = io.WriteString(w, `{"results":[{"text":"shoes","keywordMetrics":{"competition":"LOW"}}]}`)
		case strings.Contains(string(body), "pageToken"):
			_, _ = io.WriteString(w, `{"results":[{"campaign":{"id":"2"}}]}`)
		case strings.HasSuffix(r.URL.Path, ":search"):
			_, _ = io.WriteString(w, `{"results":[{"campaign":{"id":"1","networkSettings":{"targetGoogleSearch":true}}}],"nextPageToken":"next"}`)
		case strings.HasSuffix(r.URL.Path, "googleAds:mutate") && strings.Contains(string(body), "validateOnly"):
			_, _ = io.WriteString(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "googleAds:mutate"):
			_, _ = io.WriteString(w, `{"mutateOperationResponses":[{"campaignBudgetResult":{"resourceName":"customers/1/campaignBudgets/5"}},`+
				`{"campaignResult":{"resourceName":"customers/1/campaigns/6"}}]}`)
		case strings.HasSuffix(r.URL.Path, ":generate"):
			_, _ = io.WriteString(w, `{"recommendations":[{"type":"KEYWORD","keywordRecommendation":{"keyword":{"text":"shoes"}}}]}`)
		default:
			_, _ = io.WriteString(w, ok)
		}
	}))
	defer srv.Close()
	c, err := NewForTesting(t.Context(), Config{LoginCustomerID: "9", UserAgent: "test"}, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := c.Search(t.Context(), "1", "q")
	if err != nil || len(rows) != 2 || rows[1].Text("campaign.id") != "2" || rows[0].Value("campaign.network_settings.target_google_search") != true {
		t.Errorf("unexpected rows %v, error %v", rows, err)
	}
	if name, err := c.Create(t.Context(), "1", "campaigns", Object{"name": "x"}); err != nil || name != "customers/1/campaigns/2" {
		t.Errorf("unexpected name %q, error %v", name, err)
	}
	if err := c.Update(t.Context(), "customers/1/campaigns/2", Object{"name": "y"}, []string{"name", "end_date_time"}); err != nil {
		t.Error(err)
	}
	if err := c.Remove(t.Context(), "customers/1/campaigns/2"); err != nil {
		t.Error(err)
	}
	both := []Object{{"campaignBudgetOperation": Object{"create": Object{"name": "b"}}}, {"campaignOperation": Object{"create": Object{"name": "c"}}}}
	names, err := c.MutateTogether(t.Context(), "1", both, false)
	if err != nil || strings.Join(names, " ") != "customers/1/campaignBudgets/5 customers/1/campaigns/6" {
		t.Errorf("unexpected names %v, error %v", names, err)
	}
	if names, err := c.MutateTogether(t.Context(), "1", both[:1], true); err != nil || names != nil {
		t.Errorf("unexpected names %v, error %v", names, err)
	}
	if _, err := c.MutateTogether(t.Context(), "1", both[:1], false); err == nil || !strings.Contains(err.Error(), "names 2 changed objects, and 1 were sent") {
		t.Errorf("unexpected error: %v", err)
	}
	ideas, err := c.GenerateRecommendations(t.Context(), "1", Object{"recommendationTypes": []string{"KEYWORD"}})
	if err != nil || len(ideas) != 1 || ideas[0].Text("keyword_recommendation.keyword.text") != "shoes" {
		t.Errorf("unexpected suggestions %v, error %v", ideas, err)
	}
	request := Object{"keywordSeed": Object{"keywords": []string{"shoes"}}}
	planned, err := c.GenerateKeywordIdeas(t.Context(), "1", request)
	if err != nil || len(planned) != 2 || planned[0].Text("keyword_idea_metrics.avg_monthly_searches") != "90" || planned[1].Text("text") != "boots" {
		t.Errorf("unexpected ideas %v, error %v", planned, err)
	}
	if len(request) != 1 {
		t.Errorf("the caller's request became %v", request)
	}
	volumes, err := c.GenerateKeywordHistoricalMetrics(t.Context(), "1", Object{"keywords": []string{"shoes"}})
	if err != nil || len(volumes) != 1 || volumes[0].Text("keyword_metrics.competition") != "LOW" {
		t.Errorf("unexpected volumes %v, error %v", volumes, err)
	}
	want := []string{
		`POST /v26/customers/1/googleAds:search {"query":"q"}`,
		`POST /v26/customers/1/googleAds:search {"pageToken":"next","query":"q"}`,
		`POST /v26/customers/1/campaigns:mutate {"operations":[{"create":{"name":"x"}}]}`,
		`POST /v26/customers/1/campaigns:mutate {"operations":[{"update":{"name":"y","resourceName":"customers/1/campaigns/2"},"updateMask":"name,end_date_time"}]}`,
		`POST /v26/customers/1/campaigns:mutate {"operations":[{"remove":"customers/1/campaigns/2"}]}`,
		`POST /v26/customers/1/googleAds:mutate {"mutateOperations":[{"campaignBudgetOperation":{"create":{"name":"b"}}},{"campaignOperation":{"create":{"name":"c"}}}]}`,
		`POST /v26/customers/1/googleAds:mutate {"mutateOperations":[{"campaignBudgetOperation":{"create":{"name":"b"}}}],"validateOnly":true}`,
		`POST /v26/customers/1/googleAds:mutate {"mutateOperations":[{"campaignBudgetOperation":{"create":{"name":"b"}}}]}`,
		`POST /v26/customers/1/recommendations:generate {"recommendationTypes":["KEYWORD"]}`,
		`POST /v26/customers/1:generateKeywordIdeas {"keywordSeed":{"keywords":["shoes"]}}`,
		`POST /v26/customers/1:generateKeywordIdeas {"keywordSeed":{"keywords":["shoes"]},"pageToken":"more"}`,
		`POST /v26/customers/1:generateKeywordHistoricalMetrics {"keywords":["shoes"]}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nexpected:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestPlannerPages: Google takes one planner request a second, and a caller that
// gives up does not wait for the next page.
func TestPlannerPages(t *testing.T) {
	t.Parallel()
	first, last := reply{status: 200, body: `{"results":[{"text":"a"}],"nextPageToken":"more"}`}, reply{status: 200, body: `{"results":[{"text":"b"}]}`}
	for name, call := range map[string]func(*Client, context.Context) ([]Row, error){
		"ideas": func(c *Client, ctx context.Context) ([]Row, error) { return c.GenerateKeywordIdeas(ctx, "1", nil) },
		"volumes": func(c *Client, ctx context.Context) ([]Row, error) {
			return c.GenerateKeywordHistoricalMetrics(ctx, "1", nil)
		},
	} {
		c, _ := scripted(t, Config{}, first, last)
		start := time.Now()
		if rows, err := call(c, t.Context()); err != nil || len(rows) != 2 || time.Since(start) < time.Second {
			t.Errorf("%s: %v, %v after %v", name, rows, err, time.Since(start))
		}
		c, n := scripted(t, Config{}, first)
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		if _, err := call(c, ctx); !errors.Is(err, context.DeadlineExceeded) || n.Load() != 1 {
			t.Errorf("%s: %v after %d requests", name, err, n.Load())
		}
		cancel()
	}
	c, _ := scripted(t, Config{}, first, last)
	start := time.Now()
	if _, err := c.Search(t.Context(), "1", "q"); err != nil || time.Since(start) > 900*time.Millisecond {
		t.Errorf("a query waited: %v, %v", time.Since(start), err)
	}
}

// batchServer answers a query with a row for every name that it asks for,
// except campaign 3.
func batchServer(t *testing.T, queries *atomic.Int32) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries.Add(1)
		var in struct{ Query string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		_, list, _ := strings.Cut(in.Query, " IN ('")
		rows := []Object{}
		for name := range strings.SplitSeq(strings.TrimSuffix(list, "')"), "', '") {
			if !strings.HasSuffix(name, "/3") {
				rows = append(rows, Object{"campaign": Object{"resourceName": name}})
			}
		}
		_ = json.NewEncoder(w).Encode(Object{"results": rows})
	}))
	t.Cleanup(srv.Close)
	c, err := NewForTesting(t.Context(), Config{}, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	c.reads.window = 100 * time.Millisecond
	return c
}

func TestGetSharesQueries(t *testing.T) {
	t.Parallel()
	var queries atomic.Int32
	c := batchServer(t, &queries)
	get := func(ctx context.Context, i int) (Row, error) {
		return c.Get(ctx, "campaign", "campaign.resource_name", fmt.Sprintf("customers/1/campaigns/%d", i))
	}
	cancelled, cancel := context.WithCancel(t.Context())
	defer cancel()
	var wg sync.WaitGroup
	for i := range maxBatch + 10 {
		wg.Go(func() {
			ctx := t.Context()
			if i == 0 {
				ctx = cancelled // one that gives up does not harm the others
				time.AfterFunc(10*time.Millisecond, cancel)
			}
			row, err := get(ctx, i)
			switch {
			case i == 0:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("unexpected error: %v", err)
				}
			case err != nil:
				t.Errorf("%d: %v", i, err)
			case i == 3:
				if row != nil {
					t.Errorf("unexpected row: %v", row)
				}
			case row.Text("campaign.resource_name") != fmt.Sprintf("customers/1/campaigns/%d", i):
				t.Errorf("%d: the row of another object: %v", i, row)
			}
		})
	}
	wg.Wait()
	if n := queries.Load(); n != 2 { // one that is full, and one for the rest
		t.Errorf("%d queries", n)
	}
	if _, err := c.Get(t.Context(), "campaign", "x", "nonsense' OR"); err == nil {
		t.Error("an invalid name reached a query")
	}
}

// TestWritesAreSerialized: concurrent writes to one account can fail.
func TestWritesAreSerialized(t *testing.T) {
	t.Parallel()
	var active, most atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		most.Store(max(most.Load(), active.Add(1)))
		time.Sleep(5 * time.Millisecond)
		active.Add(-1)
		_, _ = io.WriteString(w, ok)
	}))
	defer srv.Close()
	c, _ := NewForTesting(t.Context(), Config{}, srv.URL)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if _, err := c.Create(t.Context(), "1", "campaigns", Object{}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if most.Load() != 1 {
		t.Errorf("%d writes at a time", most.Load())
	}
}

func TestNames(t *testing.T) {
	t.Parallel()
	customer, collection, id, err := SplitName("customers/1234567890/campaignAssets/1~2~SITELINK")
	if err != nil || customer != "1234567890" || collection != "campaignAssets" || id != "1~2~SITELINK" {
		t.Errorf("got %q %q %q %v", customer, collection, id, err)
	}
	for _, name := range []string{"", "campaigns/1", "customers/1/campaigns", "customers/1/campaigns/1/2", "customers/1/campaigns/1'"} {
		if _, _, _, err := SplitName(name); err == nil {
			t.Errorf("%q is accepted", name)
		}
	}
	if got := Camel("maximize_conversions") + Camel("name") + Camel("description1"); got != "maximizeConversionsnamedescription1" {
		t.Error(got)
	}
}
