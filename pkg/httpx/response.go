// Package httpx holds the HTTP wire contract: the CustomHttpResponse envelope,
// the central error model, and cursor pagination — all kept byte-compatible
// so the (unchanged) frontends keep working.
package httpx

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
)

// HTTPError is a domain error carrying the HTTP status + envelope code/message.
// Services return it; handlers map it via WriteError.
type HTTPError struct {
	Status int
	Code   int
	Msg    string
	// Details is optional machine-readable context for a client to act on (written as errors.details);
	// nil leaves the envelope as it always was.
	Details any
	// Cause is why, for the operator: the error of a backend the caller must not read (it names internal addresses
	// and paths). Never written to the client; WriteError logs it against the request id.
	Cause error
}

func (e *HTTPError) Error() string { return e.Msg }

// WithCause returns a copy of the error that carries cause (see HTTPError.Cause).
func (e *HTTPError) WithCause(cause error) *HTTPError {
	c := *e
	c.Cause = cause
	return &c
}

func NewError(status, code int, msg string) *HTTPError {
	return &HTTPError{Status: status, Code: code, Msg: msg}
}

// WithDetails returns a copy of the error that carries details (see HTTPError.Details).
func (e *HTTPError) WithDetails(details any) *HTTPError {
	c := *e
	c.Details = details
	return &c
}

// BadRequest/NotFound/Forbidden are HttpError factories (code == status).
func BadRequest(msg string) *HTTPError {
	return NewError(http.StatusBadRequest, http.StatusBadRequest, msg)
}
func NotFound(msg string) *HTTPError { return NewError(http.StatusNotFound, http.StatusNotFound, msg) }
func Forbidden(msg string) *HTTPError {
	return NewError(http.StatusForbidden, http.StatusForbidden, msg)
}

// AccessUnchecked is the answer when something that decides an access (the membership, the role, the project) could not
// be read: 503 "try again", with err as its Cause. "I could not look" is neither the 403 nor the 404 of a refusal, and no
// caller may take it for "this person holds nothing". An error that has its own answer keeps it.
func AccessUnchecked(err error) error {
	var he *HTTPError
	if err == nil || errors.As(err, &he) {
		return err
	}
	return NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable,
		"Your access could not be checked right now. Try again in a moment.").WithCause(err)
}

// IsAccessUnchecked reports whether err is, or would answer as, AccessUnchecked: an error without an answer of its own, or a
// 503. A caller that turns a refusal into something else (an empty field, another sentence) must not do it with this one.
func IsAccessUnchecked(err error) bool {
	var he *HTTPError
	return errors.As(AccessUnchecked(err), &he) && he.Status == http.StatusServiceUnavailable
}

// RequestIDHeader carries the request id on every response (set by the server's middleware), so
// WriteError can log it and a user can quote it.
const RequestIDHeader = "X-Request-Id"

// WriteError writes the error response for any non-nil err and returns true: a typed *HTTPError as
// its envelope, anything else as a generic 500 "internal.error", with the error logged against the
// request id and never sent to the client. A nil err writes nothing and returns false, so
// `if httpx.WriteError(w, err) { return }` falls through on success. A typed error with a Cause is logged too, as
// "backend request failed". A writer with a Failed method is told the error first (a handler that audits refusals).
func WriteError(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	if o, ok := w.(interface{ Failed(error) }); ok {
		o.Failed(err)
	}
	var he *HTTPError
	if errors.As(err, &he) {
		LogCause(w, he)
		write(w, he.Status, Response[any]{Errors: &APIError{Code: he.Code, Message: he.Msg, Details: he.Details}})
		return true
	}
	slog.Error("internal error", "err", err, "reqid", w.Header().Get(RequestIDHeader))
	Err(w, http.StatusInternalServerError, http.StatusInternalServerError, "internal.error")
	return true
}

// LogCause logs the Cause of he, when it has one, against the request id of w ("backend request failed"). WriteError
// calls it; a handler that writes the answer of an HTTPError some other way (httpx.Raw, with a report next to the
// error) must call it too, or why the backend failed is recorded nowhere.
func LogCause(w http.ResponseWriter, he *HTTPError) {
	if he.Cause != nil {
		slog.Error("backend request failed", "err", he.Cause, "status", he.Status, "answer", he.Msg, "reqid", w.Header().Get(RequestIDHeader))
	}
}

// Response is the CustomHttpResponse<T> envelope. NOTE: `errors` is a single
// object {code,message}, not an array.
type Response[T any] struct {
	Data         *T        `json:"data,omitempty"`
	Errors       *APIError `json:"errors,omitempty"`
	AuthRedirect *string   `json:"authRedirect,omitempty"`
	RedirectURL  *string   `json:"redirectUrl,omitempty"`
	Paging       *Paging   `json:"paging,omitempty"`
}

// APIError is the per-error shape: a numeric code + an i18n message key, and optionally details a
// client can act on (omitted when there are none).
type APIError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

// Paging is the CustomHttpResponse.Paging shape. Pointers so offset/total=0
// are included (offset-list) while cursor fields stay omitted, and vice-versa.
type Paging struct {
	Limit      *int    `json:"limit,omitempty"`
	Offset     *int64  `json:"offset,omitempty"`
	Total      *int64  `json:"total,omitempty"`
	NextMarker *string `json:"nextMarker,omitempty"`
	PrevMarker *string `json:"prevMarker,omitempty"`
}

func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// OK writes a 200 with a data envelope.
func OK[T any](w http.ResponseWriter, v T) {
	write(w, http.StatusOK, Response[T]{Data: &v})
}

// Empty writes a 200 with an empty envelope {} — CustomHttpResponse.single(null)
// (the null data field is omitted).
func Empty(w http.ResponseWriter) { write(w, http.StatusOK, Response[struct{}]{}) }

// Raw writes v as bare JSON (no CustomHttpResponse envelope) with the given status —
// for the handful of endpoints that return a plain object/map/list directly
// (account/details + /name, affiliate /check + /project/{id}/{config,log}).
func Raw(w http.ResponseWriter, status int, v any) { write(w, status, v) }

// Page writes a 200 with data + paging.
func Page[T any](w http.ResponseWriter, v T, p Paging) {
	write(w, http.StatusOK, Response[T]{Data: &v, Paging: &p})
}

// List writes the offset-list envelope: {data:[...], paging:{limit,offset,total}}
// — CustomHttpResponse.list(ListResponse.build(list)). items is the whole list: ?limit= and ?offset= cut the
// answered page out of it, total stays its length. Without a limit (or with 0) every row from the offset on is
// answered, however many there are. A value that is not a number, or a negative offset, is a 400, as in
// paging.Parse.
func List[T any](w http.ResponseWriter, r *http.Request, items []T) {
	if items == nil {
		items = []T{}
	}
	limit := max(50, len(items))
	offset := int64(0)
	total := int64(len(items))
	q := r.URL.Query()
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			WriteError(w, BadRequest(`invalid "limit": `+s))
			return
		}
		if n > 0 {
			limit = n
		}
	}
	if s := q.Get("offset"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			WriteError(w, BadRequest(`invalid "offset": `+s))
			return
		}
		offset = n
	}
	items = items[min(offset, total):]
	items = items[:min(limit, len(items))]
	write(w, http.StatusOK, Response[[]T]{Data: &items, Paging: &Paging{Limit: &limit, Offset: &offset, Total: &total}})
}

// Redirect writes a 200 with only a redirectUrl (CustomHttpResponse.redirect).
func Redirect(w http.ResponseWriter, url string) {
	write(w, http.StatusOK, Response[any]{RedirectURL: &url})
}

// CursorList writes the cursor-paged envelope: {data:[...], paging:{limit,
// offset:0, total:0, nextMarker?, prevMarker?}} — CustomHttpResponse.cursorList
// serializes offset+total as primitive 0 (only nulls are omitted); null markers
// are omitted.
func CursorList[T any](w http.ResponseWriter, items []T, limit int, nextMarker, prevMarker *string) {
	if items == nil {
		items = []T{}
	}
	l := limit
	off, tot := int64(0), int64(0)
	write(w, http.StatusOK, Response[[]T]{Data: &items, Paging: &Paging{Limit: &l, Offset: &off, Total: &tot, NextMarker: nextMarker, PrevMarker: prevMarker}})
}

// Accepted writes a 202 with no body.
func Accepted(w http.ResponseWriter) { w.WriteHeader(http.StatusAccepted) }

// Err writes an error envelope at the given HTTP status.
func Err(w http.ResponseWriter, status, code int, msgKey string) {
	write(w, status, Response[any]{Errors: &APIError{Code: code, Message: msgKey}})
}

// NotFoundHandler returns the error envelope for unmatched routes (so 404s
// carry the contract shape, not chi's plain-text default).
func NotFoundHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		Err(w, http.StatusNotFound, http.StatusNotFound, "not_found")
	}
}

// MethodNotAllowedHandler returns the error envelope for 405s.
func MethodNotAllowedHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		Err(w, http.StatusMethodNotAllowed, http.StatusMethodNotAllowed, "method_not_allowed")
	}
}
