// SPDX-License-Identifier: MPL-2.0

package googleads

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// ErrReadOnly is returned for a write through a read-only client.
var ErrReadOnly = errors.New("the provider is configured with `read_only = true`, so it changes nothing")

// APIError is an error response of the Google Ads API.
type APIError struct {
	HTTPStatus int
	Status     string // such as INVALID_ARGUMENT
	Message    string
	RequestID  string
	Details    []ErrorDetail
}

// ErrorDetail is one GoogleAdsError.
type ErrorDetail struct {
	Code    string // such as campaignError.DUPLICATE_CAMPAIGN_NAME
	Message string
	Field   string // such as responsive_search_ad.headlines[2].text
	Trigger string
	Topics  []string // policy topics that an ad or a keyword violates
}

func (e *APIError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Google Ads answered HTTP %d", e.HTTPStatus)
	if e.Status != "" {
		fmt.Fprintf(&b, " (%s)", e.Status)
	}
	if len(e.Details) == 0 && e.Message != "" {
		b.WriteString(": " + e.Message)
	}
	for _, d := range e.Details {
		b.WriteString("\n- ")
		if d.Field != "" {
			b.WriteString("`" + d.Field + "`: ")
		}
		b.WriteString(d.Message)
		if d.Trigger != "" {
			fmt.Fprintf(&b, " Value: %q.", d.Trigger)
		}
		if len(d.Topics) > 0 {
			fmt.Fprintf(&b, " Policy topics: %s.", strings.Join(d.Topics, ", "))
		}
		if d.Code != "" {
			b.WriteString(" (" + d.Code + ")")
		}
	}
	if hint := e.hint(); hint != "" {
		b.WriteString("\n\n" + hint)
	}
	if e.RequestID != "" {
		b.WriteString("\n\nRequest ID: " + e.RequestID)
	}
	return b.String()
}

func (e *APIError) has(codes ...string) bool {
	return slices.ContainsFunc(e.Details, func(d ErrorDetail) bool { return slices.Contains(codes, d.Code) })
}

func (e *APIError) hint() string {
	switch {
	case e.has("authorizationError.CLOUD_PROJECT_NOT_APPROVED_FOR_PRODUCTION"):
		return "The Google Cloud project that owns the service account or the OAuth client has Test access, which covers test " +
			"accounts only. Apply for Explorer access on the Google Ads API Overview page of the Google Cloud console."
	case e.has("authorizationError.DEVELOPER_TOKEN_NOT_APPROVED"):
		return "The Google Cloud project that owns the service account or the OAuth client has Explorer access, which does not " +
			"cover this method. Apply for Basic access on the Google Ads API Overview page of the Google Cloud console."
	case e.has("authorizationError.USER_PERMISSION_DENIED"):
		return "Check that the service account or user has access to this Google Ads account. When the access comes from a " +
			"manager account, set `login_customer_id` to the ID of that manager account."
	case e.has("authenticationError.NOT_ADS_USER"):
		return "The service account or user has access to no Google Ads account. An administrator adds it under Admin > " +
			"Access and security, with at least Standard access to make changes."
	case e.has("quotaError.RESOURCE_EXHAUSTED"):
		return "The daily operations of the Google Cloud project's access level may be used up. Every object that is read, " +
			"created, changed or removed can count as one."
	case e.HTTPStatus == http.StatusUnauthorized:
		return "The credentials are missing, expired or revoked."
	case e.HTTPStatus == http.StatusForbidden && len(e.Details) == 0:
		return "Check that the Google Ads API is enabled in the Google Cloud project that owns the service account or the OAuth client."
	}
	return ""
}

// IsGone reports whether err says that an object does not exist any more, which
// is what removing it is for.
func IsGone(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.has(
		"mutateError.RESOURCE_NOT_FOUND",
		"contextError.OPERATION_NOT_PERMITTED_FOR_REMOVED_RESOURCE",
		"operationAccessDeniedError.OPERATION_NOT_PERMITTED_FOR_REMOVED_RESOURCE",
	)
}

// maxWait is the longest pause between two attempts. When Google asks for more,
// such as until the daily quota is refilled, the error is reported instead.
const maxWait = time.Minute

type failure struct {
	err       error
	refused   bool          // Google did nothing, so that even a create can be repeated
	transient bool          // may pass by itself
	open      bool          // Google may have done what was asked
	after     time.Duration // how long Google asks to wait
}

type errorEnvelope struct {
	Error struct {
		Message string `json:"message"`
		Status  string `json:"status"`
		Details []struct {
			RequestID string `json:"requestId"`
			Errors    []struct {
				ErrorCode map[string]string `json:"errorCode"`
				Message   string            `json:"message"`
				Trigger   map[string]any    `json:"trigger"`
				Location  struct {
					Path []struct {
						FieldName string `json:"fieldName"`
						Index     *int   `json:"index"`
					} `json:"fieldPathElements"`
				} `json:"location"`
				Details struct {
					Quota struct {
						RetryDelay string `json:"retryDelay"`
					} `json:"quotaErrorDetails"`
					Finding struct {
						Topics []struct {
							Topic string `json:"topic"`
						} `json:"policyTopicEntries"`
					} `json:"policyFindingDetails"`
					Violation struct {
						Name string `json:"externalPolicyName"`
					} `json:"policyViolationDetails"`
				} `json:"details"`
			} `json:"errors"`
		} `json:"details"`
	} `json:"error"`
}

// classify turns an error response into one worth reading, and decides whether
// another attempt makes sense.
func classify(status int, header http.Header, body []byte) failure {
	e := &APIError{HTTPStatus: status, RequestID: header.Get("request-id")}
	f := failure{err: e}
	var env errorEnvelope
	if json.Unmarshal(body, &env) == nil {
		e.Status, e.Message = env.Error.Status, strings.TrimSpace(env.Error.Message)
	}
	for _, d := range env.Error.Details {
		if d.RequestID != "" {
			e.RequestID = d.RequestID
		}
		for _, item := range d.Errors {
			out := ErrorDetail{Message: strings.TrimSpace(item.Message)}
			for group, code := range item.ErrorCode {
				out.Code = group + "." + code
			}
			for _, v := range item.Trigger {
				out.Trigger = fmt.Sprint(v)
			}
			var path strings.Builder
			for _, p := range item.Location.Path {
				switch p.FieldName {
				case "operations", "create", "update", "remove":
					continue // the same in every request
				}
				if path.Len() > 0 {
					path.WriteByte('.')
				}
				path.WriteString(p.FieldName)
				if p.Index != nil {
					fmt.Fprintf(&path, "[%d]", *p.Index)
				}
			}
			out.Field = path.String()
			for _, t := range item.Details.Finding.Topics {
				out.Topics = append(out.Topics, t.Topic)
			}
			if name := item.Details.Violation.Name; name != "" {
				out.Topics = append(out.Topics, name)
			}
			if wait, err := time.ParseDuration(item.Details.Quota.RetryDelay); err == nil {
				f.after = max(f.after, wait)
			}
			e.Details = append(e.Details, out)
		}
	}
	if wait, err := time.ParseDuration(header.Get("Retry-After") + "s"); err == nil {
		f.after = max(f.after, wait)
	}

	switch {
	case e.has("quotaError.RESOURCE_EXHAUSTED", "quotaError.ACCESS_PROHIBITED"):
		// The daily quota: waiting a moment does not help.
	case e.has("databaseError.CONCURRENT_MODIFICATION"):
		f.refused = true // a failed mutate is rolled back as a whole
	case status == http.StatusTooManyRequests:
		f.refused = true
	case e.has("internalError.TRANSIENT_ERROR"):
		f.transient, f.open = true, true
	case status >= 500 && status != http.StatusNotImplemented:
		f.transient, f.open = true, true
	}
	return f
}
