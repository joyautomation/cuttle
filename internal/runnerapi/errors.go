package runnerapi

import "net/http"

// Error codes, in the API's error shape.
const (
	CodeUnauthenticated  = "unauthenticated"    // 401
	CodeForbidden        = "forbidden"          // 403: a browser header, or the wrong listener
	CodeLeaseLost        = "lease_lost"         // 409, with Reason: take again
	CodeAlreadyUploaded  = "already_uploaded"   // 409
	CodeUploadInProgress = "upload_in_progress" // 409: retry after the first upload ends
	CodeTokenInUse       = "token_in_use"       // 409: take later
	CodeVersionMismatch  = "version_mismatch"   // 409, with Want: stop taking
	CodeStaleRound       = "stale_round"        // 409: n isn't the lease's round
	CodeIncomplete       = "incomplete"         // 400: retry the same bytes
	CodeBadUpload        = "bad_upload"         // 400, with Detail and RoundEnded
	CodeValidation       = "validation"         // 400
	CodeTooLarge         = "too_large"          // 413, with Detail and RoundEnded for an upload
	CodeNoSpace          = "no_space"           // 507: retry the same bytes
	CodeInternal         = "internal"           // 500
)

var statuses = map[string]int{
	CodeUnauthenticated:  http.StatusUnauthorized,
	CodeForbidden:        http.StatusForbidden,
	CodeLeaseLost:        http.StatusConflict,
	CodeAlreadyUploaded:  http.StatusConflict,
	CodeUploadInProgress: http.StatusConflict,
	CodeTokenInUse:       http.StatusConflict,
	CodeVersionMismatch:  http.StatusConflict,
	CodeStaleRound:       http.StatusConflict,
	CodeIncomplete:       http.StatusBadRequest,
	CodeBadUpload:        http.StatusBadRequest,
	CodeValidation:       http.StatusBadRequest,
	CodeTooLarge:         http.StatusRequestEntityTooLarge,
	CodeNoSpace:          http.StatusInsufficientStorage,
	CodeInternal:         http.StatusInternalServerError,
}

// Codes lists every code.
var Codes = []string{
	CodeUnauthenticated, CodeForbidden, CodeLeaseLost, CodeAlreadyUploaded, CodeUploadInProgress,
	CodeTokenInUse, CodeVersionMismatch, CodeStaleRound, CodeIncomplete, CodeBadUpload,
	CodeValidation, CodeTooLarge, CodeNoSpace, CodeInternal,
}

// StatusOf is the HTTP status for a code; an unknown code is 500.
func StatusOf(code string) int {
	if s, ok := statuses[code]; ok {
		return s
	}
	return http.StatusInternalServerError
}

// Retryable reports whether a runner tries the same call again after this
// code. incomplete and no_space are retried with the same
// bytes; upload_in_progress after the first upload ends; token_in_use by
// taking later. internal is retried as a network error is.
func Retryable(code string) bool {
	switch code {
	case CodeIncomplete, CodeNoSpace, CodeUploadInProgress, CodeTokenInUse, CodeInternal:
		return true
	}
	return false
}

// Error is the error object. The extras are set only for their codes.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Reason, for lease_lost: why the lease ended.
	Reason Reason `json:"reason,omitempty"`
	// Want, for version_mismatch: Cuttle's naut version.
	Want string `json:"want,omitempty"`
	// Detail, for bad_upload and too_large: the rule the upload broke.
	Detail string `json:"detail,omitempty"`
	// RoundEnded, for a terminal upload answer: the round is over and the
	// next heartbeat says ended.
	RoundEnded bool `json:"round_ended,omitempty"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Status is the HTTP status for e.
func (e *Error) Status() int { return StatusOf(e.Code) }

// ErrorBody is every error answer's body: {"error": {...}}.
type ErrorBody struct {
	Error Error `json:"error"`
}
