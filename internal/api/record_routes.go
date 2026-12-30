package api

import "net/http"

const (
	adminCollectionsPath   = "/api/v1/collections/"
	userCollectionsPath    = "/api/v1/user/collections/"
	serviceCollectionsPath = "/api/v1/service/collections/"
	publicCollectionsPath  = "/api/v1/public/collections/"
)

func newRecordEndpoints(d Dependencies) recordEndpoints {
	e := recordEndpoints{service: d.Records, files: d.Files, hooks: d.LifecycleHooks}
	// Keep the interface nil when the optional controller is absent.
	if d.RuntimeSettings != nil {
		e.settings = d.RuntimeSettings
	}
	return e
}

// All four record surfaces have the same body, response and transfer budgets.
// Admission stays explicit at each registration, including same-origin reads
// for cookie-authenticated administrators.
func (e recordEndpoints) routes(prefix string, read, write accessPolicy) []route {
	collection := prefix + "{collection}/records"
	item := collection + "/{id}"
	page := atomicJSON(maximumRecordPageResponseBytes)
	return []route{
		{method: "GET", pattern: collection, access: read, response: page, deadline: deadlineDefault,
			handler: http.HandlerFunc(e.list)},
		{method: "POST", pattern: collection, access: write, response: page, deadline: deadlineDefault,
			maximumRequestBytes: maximumRecordRequestBytes, recordDocument: true, handler: http.HandlerFunc(e.create)},
		{method: "GET", pattern: item, access: read, response: page, deadline: deadlineDefault,
			handler: http.HandlerFunc(e.get)},
		{method: "PATCH", pattern: item, access: write, response: page, deadline: deadlineDefault,
			maximumRequestBytes: maximumRecordRequestBytes, recordDocument: true, handler: http.HandlerFunc(e.update)},
		{method: "DELETE", pattern: item, access: write, response: page, deadline: deadlineDefault,
			handler: http.HandlerFunc(e.delete)},
		{method: "POST", pattern: prefix + "batch", access: write, response: atomicJSON(maximumBatchResponseBytes),
			deadline: deadlineTransfer, maximumRequestBytes: maximumMultipartBatchRequestBytes, streamedUpload: true, handler: http.HandlerFunc(e.batch)},
	}
}

func serviceRecordRoutes(d Dependencies) []route {
	if d.ServiceTokens == nil || d.Records == nil {
		return nil
	}
	records := newRecordEndpoints(d)
	routes := records.routes(serviceCollectionsPath, accessServiceSession, accessServiceSession)
	records.access = d.RecordAccess
	return append(routes, records.routes(publicCollectionsPath, accessAnonymous, accessAnonymous)...)
}
