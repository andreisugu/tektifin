package jellyfin

import "net/http"

// wireProductionErrorBody is Jellyfin's production ExceptionMiddleware body.
// The middleware writes MediaTypeNames.Text.Plain ("text/plain") and hides the
// exception detail unless the server runs in the Development environment.
const wireProductionErrorBody = "Error processing request."

// wireExceptionClass mirrors the exception branches of Jellyfin 10.10.7's
// ExceptionMiddleware.GetStatusCode. Handlers classify failures by kind rather
// than formatting endpoint-specific messages on the wire.
type wireExceptionClass int

const (
	wireExceptionArgument wireExceptionClass = iota
	wireExceptionAuthentication
	wireExceptionSecurity
	wireExceptionResourceNotFound
	wireExceptionMethodNotAllowed
	wireExceptionInternal
)

func (c wireExceptionClass) statusCode() int {
	switch c {
	case wireExceptionArgument:
		return http.StatusBadRequest
	case wireExceptionAuthentication:
		return http.StatusUnauthorized
	case wireExceptionSecurity:
		return http.StatusForbidden
	case wireExceptionResourceNotFound:
		return http.StatusNotFound
	case wireExceptionMethodNotAllowed:
		return http.StatusMethodNotAllowed
	default:
		return http.StatusInternalServerError
	}
}

// writeWireException writes the production middleware error for one of the
// exception classes Jellyfin maps in ExceptionMiddleware.
func writeWireException(w http.ResponseWriter, class wireExceptionClass) {
	writeWireStatus(w, class.statusCode())
}

// writeWireStatus writes Jellyfin's production text/plain error body for an
// HTTP status. Extension statuses not produced by the .NET exception mapper
// (429/501/502/503) keep their status while using the same production body.
func writeWireStatus(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(wireProductionErrorBody))
}

// writeWireNotFoundProblem writes the ASP.NET NotFound() ProblemDetails shape
// used by controller actions rather than the ExceptionMiddleware text body.
func writeWireNotFoundProblem(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotFound, struct {
		Type    string `json:"type"`
		Title   string `json:"title"`
		Status  int    `json:"status"`
		TraceID string `json:"traceId"`
	}{
		Type:    "https://tools.ietf.org/html/rfc9110#section-15.5.5",
		Title:   "Not Found",
		Status:  http.StatusNotFound,
		TraceID: "00000000000000000000000000000000-0000000000000000-00",
	})
}

// writeAuthChallenge is the ASP.NET authentication challenge: status 401 with
// no content type and an empty body.
func writeAuthChallenge(w http.ResponseWriter) {
	w.WriteHeader(http.StatusUnauthorized)
}

// writeAuthorizationDenied is an authorization policy failure: status 403 with
// no content type and an empty body (distinct from a SecurityException caught
// by ExceptionMiddleware, which carries the production text/plain body).
func writeAuthorizationDenied(w http.ResponseWriter) {
	w.WriteHeader(http.StatusForbidden)
}

// writeRouteNotFound matches an unmatched endpoint in ASP.NET: an empty 404.
func writeRouteNotFound(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNotFound)
}

type wireValidationProblem struct {
	Type    string              `json:"type"`
	Title   string              `json:"title"`
	Status  int                 `json:"status"`
	Errors  map[string][]string `json:"errors"`
	TraceID string              `json:"traceId"`
}

// writeWireValidationProblem writes the RFC 9110 ProblemDetails shape used by
// ASP.NET model validation for malformed/missing request binding fields.
func writeWireValidationProblem(w http.ResponseWriter, field, message string) {
	if field == "" {
		field = "request"
	}
	if message == "" {
		message = "The request field is required."
	}
	writeJSON(w, http.StatusBadRequest, wireValidationProblem{
		Type:   "https://tools.ietf.org/html/rfc9110#section-15.5.1",
		Title:  "One or more validation errors occurred.",
		Status: http.StatusBadRequest,
		Errors: map[string][]string{field: {message}},
		// Shape matches ASP.NET's W3C trace context; validation problems are
		// immutable for clients and the value is intentionally deterministic.
		TraceID: "00000000000000000000000000000000-0000000000000000-00",
	})
}

func writeWireRequestValidationProblem(w http.ResponseWriter) {
	writeWireValidationProblem(w, "request", "The request field is required.")
}

// routeIgnoresParentalSchedule lists the official 10.10.7 policies that use
// IgnoreParentalControl (GET /Users/{userId} and GET /System/Info).
func routeIgnoresParentalSchedule(r *http.Request, lowSegs []string, lowerTrim string) bool {
	if r.Method == http.MethodGet && len(lowSegs) == 2 && lowSegs[0] == "users" &&
		lowSegs[1] != "me" && lowSegs[1] != "public" && lowSegs[1] != "new" {
		return true
	}
	return r.Method == http.MethodGet && lowerTrim == "/system/info"
}
