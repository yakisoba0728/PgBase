package api

import "net/http"

type APIError struct {
	Status  int
	Code    string
	Message string
	Details map[string][]string
}

// requestTooLargeError is the documented answer to a body over its route's
// cap. Handlers report an unreadable body as their own 400, so writeAPIError
// turns that 400 into this error when the body was cut off at the cap.
var requestTooLargeError = APIError{Status: http.StatusRequestEntityTooLarge, Code: "request_too_large", Message: "Request body is too large"}

func writeInvalidRequest(w http.ResponseWriter, r *http.Request) {
	writeAPIError(w, r, APIError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "Invalid request"})
}

func writeAPIError(w http.ResponseWriter, r *http.Request, apiError APIError) {
	if apiError.Status == http.StatusBadRequest && requestTooLarge(r) {
		apiError = requestTooLargeError
	}
	if apiError.Details == nil {
		apiError.Details = map[string][]string{}
	}
	writeJSON(w, apiError.Status, struct {
		Error struct {
			Code      string              `json:"code"`
			Message   string              `json:"message"`
			Details   map[string][]string `json:"details"`
			RequestID string              `json:"requestId"`
		} `json:"error"`
	}{Error: struct {
		Code      string              `json:"code"`
		Message   string              `json:"message"`
		Details   map[string][]string `json:"details"`
		RequestID string              `json:"requestId"`
	}{
		Code:      apiError.Code,
		Message:   apiError.Message,
		Details:   apiError.Details,
		RequestID: requestID(r.Context()),
	}})
}
