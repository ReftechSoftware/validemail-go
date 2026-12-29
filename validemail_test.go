package validemail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	key     = "secret-key-123"
	id      = "0b7f9d47-3f8e-4a41-9be2-6c1e0f2d9a11"
	good    = `{"IsValid":true,"Score":95,"Email":"a@example.com","State":"Deliverable","Reason":"ACCEPTED EMAIL","MXRecord":null,"RetryAfterSeconds":null,"EmailAdditionalInfo":[]}`
	waiting = `{"IsValid":false,"Score":0,"Email":"a@example.com","State":"Unknown","RetryAfterSeconds":60}`
	drop    = -1
	slow    = -2
)

var ctx = context.Background()

type answer struct {
	status int
	body   string
	header []string
}

type asked struct {
	method, path string
	query        url.Values
	header       http.Header
	body         string
}

// api is a local server that gives the queued answers in order and keeps what it was asked.
type api struct {
	*httptest.Server
	mu      sync.Mutex
	answers []answer
	asked   []asked
	slept   []time.Duration
}

func (a *api) add(status int, body string, header ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.answers = append(a.answers, answer{status, body, header})
}

func (a *api) requests() []asked {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.asked)
}

func (a *api) client(options ...Option) *Client {
	c := New(" "+key+" ", append([]Option{WithBaseURL(a.URL + "/")}, options...)...)
	c.sleep = func(_ context.Context, d time.Duration) error { a.slept = append(a.slept, d); return nil }
	return c
}

func start(t *testing.T) *api {
	t.Helper()
	a := &api{}
	a.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		a.asked = append(a.asked, asked{r.Method, r.URL.Path, r.URL.Query(), r.Header, string(body)})
		if len(a.answers) == 0 {
			t.Error("unexpected request")
			return
		}
		next := a.answers[0]
		a.answers = a.answers[1:]
		switch next.status {
		case drop:
			panic(http.ErrAbortHandler)
		case slow:
			time.Sleep(300 * time.Millisecond)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		for i := 0; i < len(next.header); i += 2 {
			w.Header().Set(next.header[i], next.header[i+1])
		}
		w.WriteHeader(next.status)
		io.WriteString(w, next.body)
	}))
	// Go sends a GET again by itself if a reused connection drops.
	a.Config.SetKeepAlivesEnabled(false)
	a.Start()
	t.Cleanup(a.Close)
	return a
}

func equal(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func failed(t *testing.T, err error, code string) *Error {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Code != code {
		t.Fatalf("got %v, want code %s", err, code)
	}
	if strings.Contains(fmt.Sprintf("%v %+v %#v", err, *e, e), key) {
		t.Fatal("the error shows the key")
	}
	return e
}

func TestVerify(t *testing.T) {
	a := start(t)
	a.add(200, good)
	r, err := a.client().Verify(ctx, " a+b@example.com ")
	ok(t, err)
	equal(t, *r, Result{IsValid: true, Score: 95, Email: "a@example.com", State: StateDeliverable, Reason: "ACCEPTED EMAIL"})
	q := a.requests()[0]
	equal(t, []any{q.method, q.path, q.query}, []any{"GET", "/", url.Values{"email": {"a+b@example.com"}, "token": {key}}})
	equal(t, q.header.Get("User-Agent"), "validemail-go/"+Version)
}

func TestVerifyWaitsWithinATotal(t *testing.T) {
	a := start(t)
	a.add(200, waiting)
	a.add(200, good)
	r, err := a.client().Verify(ctx, "a@example.com")
	ok(t, err)
	equal(t, r.State, StateDeliverable)
	for range 3 {
		a.add(200, waiting)
	}
	r, err = a.client().Verify(ctx, "a@example.com")
	ok(t, err)
	equal(t, r.State, StateUnknown)
	equal(t, a.slept, []time.Duration{time.Minute, time.Minute, time.Minute})
}

func TestNoWait(t *testing.T) {
	a := start(t)
	a.add(200, waiting)
	r, err := a.client(WithMaxWait(0)).Verify(ctx, "a@example.com")
	ok(t, err)
	equal(t, r.RetryAfterSeconds, 60.0)
	a.add(200, strings.Replace(waiting, "60", "null", 1))
	_, err = a.client().Verify(ctx, "a@example.com")
	ok(t, err)
	equal(t, len(a.slept), 0)
}

func TestBalance(t *testing.T) {
	a := start(t)
	a.add(200, `{"balance":0}`)
	n, err := a.client().Balance(ctx)
	ok(t, err)
	equal(t, n, int64(0))
	a.add(200, `{}`)
	_, err = a.client().Balance(ctx)
	failed(t, err, CodeAPIError)
}

func TestRateLimit(t *testing.T) {
	a := start(t)
	a.add(429, `{"error":"Rate limit exceeded"}`, "Retry-After", "2")
	a.add(429, `{"error":"Rate limit exceeded"}`)
	a.add(200, good)
	_, err := a.client().Verify(ctx, "a@example.com")
	ok(t, err)
	equal(t, a.slept, []time.Duration{2 * time.Second, time.Second})
	a.add(429, `{"error":"Rate limit exceeded"}`)
	_, err = a.client(WithMaxWait(0)).Verify(ctx, "a@example.com")
	failed(t, err, CodeRateLimited)
}

func TestPleaseTryAgainIsTriedTwiceMore(t *testing.T) {
	a := start(t)
	for range 3 {
		a.add(400, "An error occurred. Please try again.")
	}
	_, err := a.client().Verify(ctx, "a@example.com")
	equal(t, failed(t, err, CodeAPIError).Details, "An error occurred. Please try again.")
	equal(t, len(a.requests()), 3)
}

func TestErrors(t *testing.T) {
	for _, c := range []struct {
		status     int
		body, code string
	}{
		{401, `"Invalid Api Token"`, CodeInvalidAPIKey},
		{402, `{"message":"No credits","buyUrl":"https://validemail.net/buy"}`, CodeNoCredits},
		{403, "Account is inactive", CodeAccountInactive},
		{403, "<html>blocked</html>", CodeAPIError},
		{404, `{"message":"Bulk list not found.","code":404}`, CodeListNotFound},
		{400, `{"message":"The results are not ready.","error":"x","code":400}`, CodeResultsNotReady},
		{502, "<html>bad gateway</html>", CodeAPIError},
		{200, "<html>hello</html>", CodeAPIError},
	} {
		a := start(t)
		a.add(c.status, c.body)
		_, err := a.client().Verify(ctx, "a@example.com")
		e := failed(t, err, c.code)
		equal(t, e.StatusCode, c.status)
		equal(t, strings.Contains(e.Details, "<"), false)
		equal(t, e.BuyURL != "", c.status == 402)
	}
}

func TestARedirectIsNotFollowed(t *testing.T) {
	a := start(t)
	a.add(302, "", "Location", a.URL+"/elsewhere")
	_, err := a.client().Verify(ctx, "a@example.com")
	equal(t, failed(t, err, CodeAPIError).StatusCode, 302)
	equal(t, len(a.requests()), 1)
}

func TestTimeoutAndNetworkErrors(t *testing.T) {
	a := start(t)
	a.add(slow, "")
	_, err := a.client(WithTimeout(50*time.Millisecond)).Verify(ctx, "a@example.com")
	failed(t, err, CodeTimeout)
	_, err = New(key, WithBaseURL("http://127.0.0.1:1")).Verify(ctx, "a@example.com")
	failed(t, err, CodeNetworkError)
	_, err = New(key, WithBaseURL("http://bad host")).Verify(ctx, "a@example.com")
	failed(t, err, CodeInvalidInput)
}

func TestContextEndsTheCall(t *testing.T) {
	a := start(t)
	a.add(200, waiting)
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	_, err := New(key, WithBaseURL(a.URL)).Verify(short, "a@example.com") // the real sleep
	equal(t, err, context.DeadlineExceeded)
	_, err = a.client().Verify(short, "a@example.com")
	equal(t, err, context.DeadlineExceeded)
}

func TestAListFromStartToResults(t *testing.T) {
	a := start(t)
	c := a.client()
	a.add(200, `{"message":"Bulk request accepted","bulkId":"`+id+`","state":"queued"}`)
	bulkID, err := c.SubmitList(ctx, "October", []string{" a@example.com", "", "bad\xff@example.com"})
	ok(t, err)
	equal(t, bulkID, id)
	var sent map[string]any
	ok(t, json.Unmarshal([]byte(a.requests()[0].body), &sent))
	equal(t, sent, map[string]any{"key": key, "listName": "October", "emails": []any{"a@example.com", "bad\uFFFD@example.com"}})
	equal(t, []string{a.requests()[0].method, a.requests()[0].path, a.requests()[0].header.Get("Content-Type")}, []string{"POST", "/v1/bulk", "application/json"})

	a.add(200, `{"message":"Working","state":"processing","processed":1,"total":2}`)
	a.add(200, `{"message":"Ready","state":"refining","processed":2,"total":2}`)
	var seen []int64
	status, err := c.WaitForList(ctx, bulkID, 30*time.Second, func(s ListStatus) { seen = append(seen, s.Processed) })
	ok(t, err)
	equal(t, status.State, "refining")
	equal(t, seen, []int64{1, 2})
	equal(t, a.slept, []time.Duration{30 * time.Second})
	equal(t, a.requests()[1].query, url.Values{"id": {id}, "key": {key}})

	a.add(200, "\ufeffEmail,Name,State\r\na@example.com,,Deliverable\r\n\"b@example.com\",\"Zoë, B\",Unknown\r\n", "Content-Type", "text/csv")
	rows, err := c.ListResults(ctx, bulkID)
	ok(t, err)
	equal(t, rows, []map[string]string{
		{"Email": "a@example.com", "Name": "", "State": "Deliverable"},
		{"Email": "b@example.com", "Name": "Zoë, B", "State": "Unknown"},
	})
}

func TestWaitingStopsWhenTheListIsStopped(t *testing.T) {
	for _, state := range []string{"paused", "failed", "cancelled", "not_started"} {
		a := start(t)
		a.add(200, `{"message":"Stopped","state":"`+state+`","processed":1,"total":2}`)
		_, err := a.client().WaitForList(ctx, id, time.Second, nil)
		e := failed(t, err, CodeListStopped)
		equal(t, []string{e.Details, e.BulkID}, []string{state, id})
		equal(t, len(a.slept), 0)
	}
}

func TestWaitingSurvivesAShortOutageOnly(t *testing.T) {
	a := start(t)
	c := a.client()
	a.add(502, `{"message":"The list could not be read. Please try again.","code":502}`)
	a.add(drop, "")
	a.add(200, `{"message":"Ready","state":"completed","processed":2,"total":2}`)
	_, err := c.WaitForList(ctx, id, 30*time.Second, nil)
	ok(t, err)
	equal(t, len(a.slept), 2)
	for range 6 {
		a.add(502, "<html>bad gateway</html>")
	}
	_, err = c.WaitForList(ctx, id, 30*time.Second, nil)
	failed(t, err, CodeAPIError)
	a.add(401, "Invalid Api Token")
	_, err = c.WaitForList(ctx, id, 30*time.Second, nil)
	failed(t, err, CodeInvalidAPIKey)
}

func TestASubmittedListIsNeverSentTwice(t *testing.T) {
	a := start(t)
	c := a.client()
	submit := func() error { _, err := c.SubmitList(ctx, "October", []string{"a@example.com"}); return err }
	a.add(drop, "")
	failed(t, submit(), CodeNetworkError)
	a.add(400, "Error. Please try again.")
	failed(t, submit(), CodeAPIError)
	a.add(502, `{"message":"Did not start","bulkId":"`+id+`","state":"not_started"}`)
	equal(t, failed(t, submit(), CodeListNotStarted).BulkID, id)
	a.add(409, "The user already has too many active bulk jobs.")
	failed(t, submit(), CodeTooManyLists)
	equal(t, len(a.requests()), 4)
}

func TestBadInputIsRefusedBeforeAnyRequest(t *testing.T) {
	a := start(t)
	c := a.client()
	one := []string{"a@example.com"}
	_, err := c.Verify(ctx, " ")
	failed(t, err, CodeInvalidInput)
	_, err = c.SubmitList(ctx, "x", nil)
	failed(t, err, CodeInvalidInput)
	_, err = c.SubmitList(ctx, " ", one)
	failed(t, err, CodeInvalidInput)
	_, err = c.SubmitList(ctx, "x", slices.Repeat(one, 40001))
	failed(t, err, CodeInvalidInput)
	_, err = c.WaitForList(ctx, id, 0, nil)
	failed(t, err, CodeInvalidInput)
	_, err = New(" ", WithBaseURL(a.URL)).Verify(ctx, "a@example.com")
	failed(t, err, CodeInvalidAPIKey)
	equal(t, len(a.requests()), 0)
}

func TestTheKeyIsNotPrinted(t *testing.T) {
	c := New(key)
	if s := fmt.Sprintf("%v %+v %#v %s %v %+v %#v", c, c, c, c, *c, *c, *c); strings.Contains(s, key) {
		t.Fatal(s)
	}
}
