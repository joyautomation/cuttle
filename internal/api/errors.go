package api

import (
	"errors"
	"net/http"

	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/store"
)

// Error codes: stable strings the overlay switches on.
const (
	CodeStaleRound      = "stale_round"  // 409; Current holds the current round
	CodeStaleValues     = "stale_values" // 409; somebody set values since: read the list again
	CodeWrongOrigin     = authz.CodeWrongOrigin
	CodeUnauthenticated = authz.CodeUnauthenticated
	CodeForbidden       = authz.CodeForbidden
	CodeValidation      = "validation"
	CodeNotFound        = "not_found"
	CodeTooLarge        = "too_large"
	CodeBadType         = "bad_type"
	CodeWrongState      = "wrong_state" // 409: e.g. approve when not in review
	CodeInternal        = "internal"

	// To an instance only: its page says them in its own words.
	CodeTooManyOpen   = "too_many_open"  // 409: its open requests are at the limit
	CodeTooManyToday  = "too_many_today" // 409: so are those of the day
	CodeWrongInstance = "wrong_instance" // 403: the newest go-ahead doesn't name it, or it is the builder
	CodeNoGoAhead     = "no_go_ahead"    // 409: the builder has none yet that says what is whose
	CodeBusy          = "busy"           // 503: too many calls of it at once, or one too soon

	// From an instance to its pages, about the builder that it passes requests on to.
	CodeNoBuilder = "no_builder" // 503: the builder can't be reached, and nothing was sent
	CodeNoAnswer  = "no_answer"  // 504: it didn't answer, and may or may not have the request
	CodeNotTaken  = "not_taken"  // 409: it takes no request from this instance
	CodeNoRight   = "no_right"   // 409: the instance's token is for reports only, as nobody gave it more
)

var statuses = map[string]int{
	CodeStaleRound:      http.StatusConflict,
	CodeStaleValues:     http.StatusConflict,
	CodeWrongOrigin:     http.StatusForbidden,
	CodeUnauthenticated: http.StatusUnauthorized,
	CodeForbidden:       http.StatusForbidden,
	CodeValidation:      http.StatusBadRequest,
	CodeNotFound:        http.StatusNotFound,
	CodeTooLarge:        http.StatusRequestEntityTooLarge,
	CodeBadType:         http.StatusUnsupportedMediaType,
	CodeWrongState:      http.StatusConflict,
	CodeInternal:        http.StatusInternalServerError,
	CodeTooManyOpen:     http.StatusConflict,
	CodeTooManyToday:    http.StatusConflict,
	CodeWrongInstance:   http.StatusForbidden,
	CodeNoGoAhead:       http.StatusConflict,
	CodeBusy:            http.StatusServiceUnavailable,
	CodeNoBuilder:       http.StatusServiceUnavailable,
	CodeNoAnswer:        http.StatusGatewayTimeout,
	CodeNotTaken:        http.StatusConflict,
	CodeNoRight:         http.StatusConflict,
}

// Error is a failure the client sees. Its body is ErrorBody.
type Error struct {
	Code    string    `json:"code"`
	Message string    `json:"message"`
	Current *RoundRef `json:"current,omitempty"` // for stale_round
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Status is the HTTP status for the error's code.
func (e *Error) Status() int {
	if s, ok := statuses[e.Code]; ok {
		return s
	}
	return http.StatusInternalServerError
}

// ErrorBody is the JSON body of every error answer: {"error":{...}}.
type ErrorBody struct {
	Error Error `json:"error"`
}

// AsError turns any error into the one the client sees. An authz refusal
// keeps its code; anything that isn't an *Error is internal, and its text
// is not shown.
func AsError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	var wrong *store.WrongStateError
	if errors.As(err, &wrong) {
		return &Error{Code: CodeWrongState, Message: wrong.Error()}
	}
	var stale *store.StaleError
	if errors.As(err, &stale) {
		return &Error{Code: CodeStaleRound, Message: stale.Error(),
			Current: &RoundRef{Round: stale.Round, Commit: stale.Commit, Tree: stale.Tree}}
	}
	if errors.Is(err, store.ErrNotFound) {
		return &Error{Code: CodeNotFound, Message: "no such request"}
	}
	if r, ok := authz.IsRefusal(err); ok {
		return &Error{Code: r.Code, Message: r.Msg}
	}
	return &Error{Code: CodeInternal, Message: "internal error"}
}
