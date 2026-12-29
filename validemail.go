// Package validemail is the official Go client for the ValidEmail email
// verification API (https://validemail.net). It checks whether an email address
// can receive mail, without sending an email to it.
//
// Use it on a server only: in an app you give to others, anyone could read your
// API key. New accounts get 10 free credits, and one check costs 1 credit.
package validemail

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Version is the version of this package.
const Version = "0.1.0"

const maxListSize = 40000

// The usual values of [Result.State]. Treat any other value as [StateUnknown].
const (
	StateDeliverable    = "Deliverable"
	StateNotDeliverable = "Not Deliverable"
	StateUnknown        = "Unknown"
	// StateInvalidFormat is returned for an address without exactly one "@".
	StateInvalidFormat = "INVALID EMAIL FORMAT"
)

// Result is the API's answer for one address.
type Result struct {
	// IsValid is false for an unknown address too, so test State first.
	IsValid bool
	// Score goes from 0 to 100.
	Score int
	Email string
	// State says whether the address can receive mail. See the State constants.
	State  string
	Reason string
	Domain string
	// Free is true for a free email provider, such as Gmail.
	Free bool
	// Role is true for a shared inbox, such as info@.
	Role bool
	// Disposable is true for a throwaway address.
	Disposable bool
	// AcceptAll is true if the domain accepts every address.
	AcceptAll bool
	// Tag is true for an address with a tag, such as name+tag@example.com.
	Tag      bool
	MXRecord string
	// RetryAfterSeconds is above 0 if there is no final answer yet.
	RetryAfterSeconds float64
}

// ListStatus is the progress of a list.
type ListStatus struct {
	// State is queued, processing, refining, completed, paused, failed,
	// cancelled or not_started. The results can be read from refining on.
	State     string `json:"state"`
	Message   string `json:"message"`
	Processed int64  `json:"processed"`
	Total     int64  `json:"total"`
}

// Client calls the ValidEmail API. Create one with [New]. It is safe for use by
// several goroutines at once.
type Client struct {
	apiKey  string
	baseURL string
	maxWait time.Duration
	http    *http.Client
	sleep   func(context.Context, time.Duration) error
}

// Option changes a setting of a [Client].
type Option func(*Client)

// WithMaxWait sets the longest total wait per call, for slow mail servers and
// rate limits. The default is 150 seconds; 0 never waits.
func WithMaxWait(d time.Duration) Option { return func(c *Client) { c.maxWait = d } }

// WithTimeout sets the time limit of each request. The default is 60 seconds.
func WithTimeout(d time.Duration) Option { return func(c *Client) { c.http.Timeout = d } }

// WithBaseURL sends the requests to another address, for example in a test.
func WithBaseURL(address string) Option {
	return func(c *Client) { c.baseURL = strings.TrimSuffix(address, "/") }
}

// New returns a client that uses your API key, from the dashboard at
// https://validemail.net. Without a key, every call fails with [CodeInvalidAPIKey].
func New(apiKey string, options ...Option) *Client {
	c := &Client{
		apiKey:  clean(apiKey),
		baseURL: "https://api.validemail.net",
		maxWait: 150 * time.Second,
		// A redirect is not followed, so the key stays with ValidEmail.
		http: &http.Client{
			Timeout:       60 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		sleep: sleep,
	}
	for _, option := range options {
		option(c)
	}
	return c
}

// String keeps the API key out of logs.
func (c Client) String() string { return "validemail.Client{apiKey: ***}" }

// GoString keeps the API key out of logs.
func (c Client) GoString() string { return c.String() }

// Verify checks one address. It costs 1 credit; asking again about an unfinished
// address is free.
//
// If a mail server does not answer at once, Verify waits and asks again, up to
// the limit set with [WithMaxWait].
func (c *Client) Verify(ctx context.Context, email string) (*Result, error) {
	email = clean(email)
	if email == "" {
		return nil, badInput("an email address is required")
	}
	w := c.waiter()
	for {
		var result Result
		err := c.json(ctx, w, http.MethodGet, "/", url.Values{"email": {email}, "token": {c.apiKey}}, nil, "State", &result)
		if err != nil {
			return nil, err
		}
		if result.State != StateUnknown || result.RetryAfterSeconds <= 0 {
			return &result, nil
		}
		waited, err := w.wait(ctx, seconds(result.RetryAfterSeconds))
		if err != nil {
			return nil, err
		}
		if !waited {
			return &result, nil
		}
	}
}

// Balance returns the number of credits left. It is free.
func (c *Client) Balance(ctx context.Context) (int64, error) {
	var answer struct {
		Balance int64 `json:"balance"`
	}
	err := c.json(ctx, c.waiter(), http.MethodGet, "/balance", url.Values{"token": {c.apiKey}}, nil, "balance", &answer)
	return answer.Balance, err
}

// SubmitList submits up to 40,000 addresses and returns the list's id. It costs
// 1 credit for each address checked.
//
// The list is never sent again by itself after a lost connection, because it may
// have arrived. Look in your dashboard before you retry.
func (c *Client) SubmitList(ctx context.Context, name string, emails []string) (string, error) {
	addresses := make([]string, 0, len(emails))
	for _, email := range emails {
		if email = clean(email); email != "" {
			addresses = append(addresses, email)
		}
	}
	name = clean(name)
	switch {
	case len(addresses) == 0:
		return "", badInput("at least one email address is required")
	case len(addresses) > maxListSize:
		return "", badInput("a list can hold 40,000 addresses at most")
	case name == "":
		return "", badInput("a list name is required")
	}
	body, err := json.Marshal(map[string]any{"key": c.apiKey, "listName": name, "emails": addresses})
	if err != nil {
		return "", err
	}
	var answer struct {
		BulkID string `json:"bulkId"`
	}
	err = c.json(ctx, c.waiter(), http.MethodPost, "/v1/bulk", nil, body, "bulkId", &answer)
	return answer.BulkID, err
}

// ListStatus returns the progress of a list. It is free.
func (c *Client) ListStatus(ctx context.Context, bulkID string) (*ListStatus, error) {
	var status ListStatus
	err := c.json(ctx, c.waiter(), http.MethodGet, "/v1/bulk/status", c.list(bulkID), nil, "state", &status)
	if err != nil {
		return nil, err
	}
	return &status, nil
}

// WaitForList asks for the status every poll (30 seconds is a good choice, 1
// second the least) until the results are ready, and returns the last status. It
// can take minutes or longer, so use it in a script or a background job; ctx can
// limit the wait. If onStatus is not nil, it is called with every status.
//
// It fails with [CodeListStopped] if the list cannot finish by itself, for example
// when the credits run out. A short outage is waited out: it gives up after six
// failed requests in a row.
func (c *Client) WaitForList(ctx context.Context, bulkID string, poll time.Duration, onStatus func(ListStatus)) (*ListStatus, error) {
	if poll < time.Second {
		return nil, badInput("poll must be 1 second or more")
	}
	failures := 0
	for {
		status, err := c.ListStatus(ctx, bulkID)
		if err != nil {
			var e *Error
			passing := errors.As(err, &e) && (e.Code == CodeNetworkError || e.Code == CodeTimeout || e.StatusCode >= 500)
			failures++
			if !passing || failures > 5 {
				return nil, err
			}
		} else {
			failures = 0
			if onStatus != nil {
				onStatus(*status)
			}
			switch status.State {
			case "completed", "refining":
				return status, nil
			case "paused", "failed", "cancelled", "not_started":
				message := status.Message
				if message == "" {
					message = "the list is " + status.State
				}
				return status, &Error{Code: CodeListStopped, Message: message, Details: status.State, BulkID: bulkID}
			}
		}
		if err := c.sleep(ctx, poll); err != nil {
			return nil, err
		}
	}
}

// DownloadList returns the results of a list as CSV text. It is free.
func (c *Client) DownloadList(ctx context.Context, bulkID string) (string, error) {
	answer, err := c.request(ctx, c.waiter(), http.MethodGet, "/v1/bulk/downloadcsv", c.list(bulkID), nil)
	if err != nil {
		return "", err
	}
	if answer.status == http.StatusOK && strings.Contains(answer.header.Get("Content-Type"), "csv") {
		return string(answer.body), nil
	}
	return "", toError(answer)
}

// ListResults returns the results of a list, one map per address, with the CSV's
// column names as keys, such as "Email", "State" and "Score".
func (c *Client) ListResults(ctx context.Context, bulkID string) ([]map[string]string, error) {
	text, err := c.DownloadList(ctx, bulkID)
	if err != nil {
		return nil, err
	}
	reader := csv.NewReader(strings.NewReader(text))
	reader.FieldsPerRecord = -1
	rows, err := reader.ReadAll()
	if err != nil {
		return nil, &Error{Code: CodeAPIError, Message: "the results could not be read", StatusCode: http.StatusOK, Details: err.Error()}
	}
	if len(rows) == 0 {
		return nil, nil
	}
	results := make([]map[string]string, 0, len(rows)-1)
	for _, row := range rows[1:] {
		result := make(map[string]string, len(rows[0]))
		for i, column := range rows[0] {
			if i < len(row) {
				result[column] = row[i]
			} else {
				result[column] = ""
			}
		}
		results = append(results, result)
	}
	return results, nil
}

func (c *Client) list(bulkID string) url.Values {
	return url.Values{"id": {bulkID}, "key": {c.apiKey}}
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func (c *Client) json(ctx context.Context, w *waiter, method, path string, query url.Values, body []byte, expected string, into any) error {
	answer, err := c.request(ctx, w, method, path, query, body)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if answer.status == http.StatusOK && json.Unmarshal(answer.body, &fields) == nil {
		if value, ok := fields[expected]; ok && string(value) != "null" && json.Unmarshal(answer.body, into) == nil {
			return nil
		}
	}
	return toError(answer)
}

func (c *Client) request(ctx context.Context, w *waiter, method, path string, query url.Values, body []byte) (*response, error) {
	if c.apiKey == "" {
		return nil, &Error{Code: CodeInvalidAPIKey, Message: "an API key is required"}
	}
	failures := 0
	for {
		answer, err := c.deliver(ctx, method, path, query, body)
		if err != nil {
			return nil, err
		}
		var pause time.Duration
		if answer.status == http.StatusTooManyRequests {
			after, _ := strconv.ParseFloat(answer.header.Get("Retry-After"), 64)
			pause = max(seconds(after), time.Second)
		} else if method == http.MethodGet && answer.status == http.StatusBadRequest && failures < 2 &&
			strings.Contains(strings.ToLower(string(answer.body)), "please try again") {
			// The API's answer to a passing internal error. Asking again does not use another credit.
			failures++
			pause = time.Second
		} else {
			return answer, nil
		}
		waited, err := w.wait(ctx, pause)
		if err != nil {
			return nil, err
		}
		if !waited {
			return answer, nil
		}
	}
}

func (c *Client) deliver(ctx context.Context, method, path string, query url.Values, body []byte) (*response, error) {
	address := c.baseURL + path
	if query != nil {
		address += "?" + query.Encode()
	}
	request, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		// The error text holds the address, and with it the key.
		return nil, badInput("the base URL is not valid")
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "validemail-go/"+Version)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	answer, err := c.http.Do(request)
	if err != nil {
		return nil, c.failure(ctx, err)
	}
	defer answer.Body.Close()
	text, err := io.ReadAll(answer.Body)
	if err != nil {
		return nil, c.failure(ctx, err)
	}
	text = bytes.TrimPrefix(text, []byte("\xef\xbb\xbf"))
	return &response{answer.StatusCode, answer.Header, bytes.ToValidUTF8(text, []byte("\uFFFD"))}, nil
}

func (c *Client) failure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// A *url.Error prints the address of the request, and with it the key.
	var address *url.Error
	if errors.As(err, &address) {
		err = address.Err
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return &Error{Code: CodeTimeout, Message: "ValidEmail did not answer in time"}
	}
	return &Error{Code: CodeNetworkError, Message: "could not reach ValidEmail", Details: err.Error()}
}

// waiter keeps the total wait of one call within the limit.
type waiter struct {
	left  time.Duration
	sleep func(context.Context, time.Duration) error
}

func (c *Client) waiter() *waiter { return &waiter{c.maxWait, c.sleep} }

// wait sleeps, or returns false if that would go over the total allowed.
func (w *waiter) wait(ctx context.Context, d time.Duration) (bool, error) {
	if d > w.left {
		return false, nil
	}
	w.left -= d
	return true, w.sleep(ctx, d)
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func seconds(s float64) time.Duration {
	if !(s > 0) {
		return 0
	}
	return time.Duration(math.Min(s, 1e6) * float64(time.Second))
}

// clean trims a value. An address that is not valid UTF-8 cannot be right, and
// must not make a whole list fail.
func clean(s string) string { return strings.TrimSpace(strings.ToValidUTF8(s, "\uFFFD")) }
