package validemail

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// The values of [Error.Code].
const (
	CodeInvalidInput    = "invalid_input"     // refused before any request, for example an empty address
	CodeInvalidAPIKey   = "invalid_api_key"   // the API key is missing or not valid
	CodeNoCredits       = "no_credits"        // not enough credits; BuyURL may hold the checkout link
	CodeAccountInactive = "account_inactive"  // the account is not active
	CodeRateLimited     = "rate_limited"      // too many requests, and the allowed wait is over
	CodeTimeout         = "timeout"           // no answer in time
	CodeNetworkError    = "network_error"     // ValidEmail could not be reached
	CodeListStopped     = "list_stopped"      // the list cannot finish by itself; Details says why
	CodeListNotStarted  = "list_not_started"  // the list was stored but did not start; start it from the dashboard
	CodeListNotFound    = "list_not_found"    // this account has no such list
	CodeResultsNotReady = "results_not_ready" // the list is still being checked
	CodeTooManyLists    = "too_many_lists"    // wait for another list to finish first
	CodeAPIError        = "api_error"         // any other answer; see StatusCode and Details
)

// Error is a failed call. It never holds your API key. If ctx ends first, the call
// returns ctx.Err() instead.
type Error struct {
	// Code says what went wrong. See the Code constants.
	Code    string
	Message string
	// StatusCode is the HTTP status, or 0 if there was no answer.
	StatusCode int
	// Details holds the API's own words, if any.
	Details string
	// BuyURL is a checkout link, if the API gave one with [CodeNoCredits].
	BuyURL string
	BulkID string
}

func (e *Error) Error() string { return "validemail: " + e.Message + " (" + e.Code + ")" }

func badInput(message string) error { return &Error{Code: CodeInvalidInput, Message: message} }

func toError(answer *response) error {
	var body struct {
		Message any    `json:"message"`
		Error   any    `json:"error"`
		State   string `json:"state"`
		BuyURL  string `json:"buyUrl"`
		BulkID  string `json:"bulkId"`
	}
	text := string(answer.body)
	var plain string // some of the API's plain messages arrive as a JSON string
	if json.Unmarshal(answer.body, &plain) == nil {
		text = plain
	} else if json.Unmarshal(answer.body, &body) == nil {
		text = ""
		if message, ok := body.Message.(string); ok && message != "" {
			text = message
		} else if message, ok := body.Error.(string); ok {
			text = message
		}
	}
	details := strings.TrimSpace(text)
	if strings.HasPrefix(details, "<") { // an HTML page from a proxy is of no use to the caller
		details = ""
	}
	if letters := []rune(details); len(letters) > 300 {
		details = string(letters[:300])
	}
	says := func(words string) bool { return strings.Contains(strings.ToLower(details), words) }

	e := &Error{StatusCode: answer.status, Details: details, BuyURL: body.BuyURL, BulkID: body.BulkID}
	switch {
	case answer.status == http.StatusUnauthorized:
		e.Code, e.Message = CodeInvalidAPIKey, "the API key is not valid"
	case answer.status == http.StatusPaymentRequired:
		e.Code, e.Message = CodeNoCredits, "the account does not have enough credits"
	case answer.status == http.StatusForbidden && says("inactive"): // a firewall also answers 403
		e.Code, e.Message = CodeAccountInactive, "the account is not active"
	case answer.status == http.StatusTooManyRequests:
		e.Code, e.Message = CodeRateLimited, "rate limit reached"
	case answer.status == http.StatusNotFound && says("bulk list"):
		e.Code, e.Message = CodeListNotFound, "this account has no such list"
	case answer.status == http.StatusBadRequest && says("results are not ready"):
		e.Code, e.Message = CodeResultsNotReady, "the results are not ready yet"
	case answer.status == http.StatusConflict:
		e.Code, e.Message = CodeTooManyLists, "too many lists are being processed; wait for one to finish"
	case body.State == "not_started":
		e.Code, e.Message = CodeListNotStarted, "the list was stored but did not start; start it from the dashboard and do not submit it again"
	default:
		e.Code, e.Message = CodeAPIError, fmt.Sprintf("ValidEmail could not answer (HTTP %d)", answer.status)
	}
	return e
}
