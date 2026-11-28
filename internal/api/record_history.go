package api

import (
	"context"
	"errors"
	"net/http"
	neturl "net/url"
	"strconv"

	"github.com/yakisoba0728/PgBase/internal/recordops"
)

// RecordHistory reads a record's committed change history. The record
// operation service implements it; with a RecordService that does not, the
// route answers like a record route without a record service.
type RecordHistory interface {
	History(context.Context, recordops.HistoryRequest) (recordops.HistoryPage, error)
}

func recordHistoryRoutes(dependencies Dependencies) []route {
	history, _ := dependencies.Records.(RecordHistory)
	return []route{{method: "GET", pattern: "/api/v1/collections/{collection}/records/{id}/history", access: accessAdminSameOriginRead,
		response: atomicJSON(maximumRecordPageResponseBytes), deadline: deadlineDefault, handler: recordHistoryHandler(history)}}
}

func recordHistoryHandler(history RecordHistory) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values, err := neturl.ParseQuery(r.URL.RawQuery)
		if err != nil || duplicateSingleton(values, "before", "limit") || hasUnexpectedQuery(values, "before", "limit") {
			writeInvalidRecordRequest(w, r)
			return
		}
		var before int64
		if raw := values.Get("before"); raw != "" {
			before, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || before < 1 {
				writeInvalidRecordRequest(w, r)
				return
			}
		}
		limit := 0
		if raw := values.Get("limit"); raw != "" {
			limit, err = strconv.Atoi(raw)
			if err != nil || limit < 1 || limit > recordops.MaximumHistoryLimit {
				writeInvalidRecordRequest(w, r)
				return
			}
		}
		id, ok := recordID(w, r)
		if !ok {
			return
		}
		if history == nil {
			writeRecordError(w, r, errors.New("record history is unavailable"))
			return
		}
		principal, ok := recordPrincipal(w, r)
		if !ok {
			return
		}
		page, err := history.History(r.Context(), recordops.HistoryRequest{
			Principal: principal, RequestID: requestID(r.Context()), Collection: r.PathValue("collection"),
			PublicID: id, Before: before, Limit: limit,
		})
		if err != nil {
			writeRecordError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, page)
	})
}
