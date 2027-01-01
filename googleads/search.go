// SPDX-License-Identifier: MPL-2.0

package googleads

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

var namePattern = regexp.MustCompile(`^customers/([0-9]+)/([A-Za-z]+)/([A-Za-z0-9_~-]+)$`)

// SplitName splits a resource name such as `customers/1234567890/campaigns/111`
// into the account, the collection and the ID.
func SplitName(name string) (customer, collection, id string, err error) {
	m := namePattern.FindStringSubmatch(name)
	if m == nil {
		return "", "", "", fmt.Errorf("%q is not a resource name such as `customers/1234567890/campaigns/111`", name)
	}
	return m[1], m[2], m[3], nil
}

// Row is a row of a query's result, with names in lowerCamelCase.
type Row map[string]any

// Value returns the value at a path written as in a query, such as
// `campaign.network_settings.target_google_search`, or nil.
func (r Row) Value(path string) any {
	var v any = map[string]any(r)
	for name := range strings.SplitSeq(path, ".") {
		object, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = object[Camel(name)]
	}
	return v
}

// Text returns the string at a path, or "".
func (r Row) Text(path string) string {
	s, _ := r.Value(path).(string)
	return s
}

// Camel converts a field name from snake_case to lowerCamelCase.
func Camel(name string) string {
	parts := strings.Split(name, "_")
	for i, p := range parts[1:] {
		if p != "" {
			parts[i+1] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, "")
}

// Search runs a query in the Google Ads Query Language and returns every row.
func (c *Client) Search(ctx context.Context, customer, query string) ([]Row, error) {
	return c.pages(ctx, "customers/"+customer+"/googleAds:search", Object{"query": query}, 0)
}

// plannerPause keeps to the one request a second that Google takes from the keyword
// planner for each account. It refuses more with the error for a used-up daily quota,
// which is not worth a retry, and the pages before it would be lost.
const plannerPause = time.Second

// pages sends a request as often as it takes to get every page of its results, with
// a pause in between.
func (c *Client) pages(ctx context.Context, path string, request Object, pause time.Duration) ([]Row, error) {
	rows := []Row{}
	in := maps.Clone(request)
	if in == nil {
		in = Object{}
	}
	for {
		var out struct {
			Results       []Row  `json:"results"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := c.call(ctx, read, http.MethodPost, path, in, &out); err != nil {
			return nil, err
		}
		rows = append(rows, out.Results...)
		if out.NextPageToken == "" {
			return rows, nil
		}
		in["pageToken"] = out.NextPageToken
		select {
		case <-time.After(pause):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Validate checks a query without running it.
func (c *Client) Validate(ctx context.Context, customer, query string) error {
	return c.call(ctx, read, http.MethodPost, "customers/"+customer+"/googleAds:search", Object{"query": query, "validateOnly": true}, nil)
}

// GenerateRecommendations returns what Google suggests for a campaign that need not
// exist yet. It changes nothing. The request is a GenerateRecommendationsRequest
// without its customer; Google answers one that lacks data with no suggestion
// rather than an error.
func (c *Client) GenerateRecommendations(ctx context.Context, customer string, request Object) ([]Row, error) {
	var out struct {
		Recommendations []Row `json:"recommendations"`
	}
	if err := c.call(ctx, read, http.MethodPost, "customers/"+customer+"/recommendations:generate", request, &out); err != nil {
		return nil, err
	}
	return out.Recommendations, nil
}

// GenerateKeywordIdeas returns keywords with their search volumes, for a
// GenerateKeywordIdeasRequest without its customer. The Google Cloud project needs
// Basic access, and Google takes one request a second for each account: the pages of
// one call keep to that, separate calls are up to the caller.
func (c *Client) GenerateKeywordIdeas(ctx context.Context, customer string, request Object) ([]Row, error) {
	return c.pages(ctx, "customers/"+customer+":generateKeywordIdeas", request, plannerPause)
}

// GenerateKeywordHistoricalMetrics returns the search volumes of given keywords, for
// a GenerateKeywordHistoricalMetricsRequest without its customer. Google merges
// keywords that it takes for the same. The limits of GenerateKeywordIdeas apply.
func (c *Client) GenerateKeywordHistoricalMetrics(ctx context.Context, customer string, request Object) ([]Row, error) {
	return c.pages(ctx, "customers/"+customer+":generateKeywordHistoricalMetrics", request, plannerPause)
}

// SelectQuery returns the query that reads the named objects.
func SelectQuery(resource, fields string, names ...string) string {
	return fmt.Sprintf("SELECT %s FROM %s WHERE %s.resource_name IN ('%s')", fields, resource, resource, strings.Join(names, "', '"))
}

// Get returns the row of one object, or nil when there is none. The resource is
// written as in a query, such as `ad_group`, and fields is the list to select.
//
// A query counts as one operation of the daily quota however many rows it
// returns, and Terraform refreshes objects one by one. Reads of the same kind
// that arrive together therefore share a query.
func (c *Client) Get(ctx context.Context, resource, fields, name string) (Row, error) {
	customer, _, _, err := SplitName(name)
	if err != nil {
		return nil, err
	}
	b := c.reads.join(batchKey{customer, resource, fields}, name, func(names []string) ([]Row, error) {
		// The query outlives a caller that gives up, because others wait for it.
		return c.Search(context.WithoutCancel(ctx), customer, SelectQuery(resource, fields, names...))
	})
	select {
	case <-b.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if b.err != nil {
		return nil, b.err
	}
	return b.rows[name], nil
}

const maxBatch = 500

type batchKey struct{ customer, resource, fields string }

type batch struct {
	names []string
	done  chan struct{}
	rows  map[string]Row
	err   error
}

// batcher collects reads for a moment and answers them with one query.
type batcher struct {
	window  time.Duration
	mu      sync.Mutex
	pending map[batchKey]*batch
}

func (b *batcher) join(key batchKey, name string, query func(names []string) ([]Row, error)) *batch {
	b.mu.Lock()
	defer b.mu.Unlock()
	current := b.pending[key]
	if current == nil {
		current = &batch{done: make(chan struct{})}
		b.pending[key] = current
		time.AfterFunc(b.window, func() {
			b.mu.Lock()
			if b.pending[key] == current {
				delete(b.pending, key)
			}
			b.mu.Unlock()
			rows, err := query(current.names)
			current.rows, current.err = make(map[string]Row, len(rows)), err
			for _, row := range rows {
				current.rows[row.Text(key.resource+".resource_name")] = row
			}
			close(current.done)
		})
	}
	current.names = append(current.names, name)
	if len(current.names) >= maxBatch {
		delete(b.pending, key) // full: the next read starts another
	}
	return current
}
