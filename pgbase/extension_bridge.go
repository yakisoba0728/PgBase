package pgbase

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/api"
	"github.com/yakisoba0728/PgBase/internal/filestore"
	"github.com/yakisoba0728/PgBase/internal/identity"
	"github.com/yakisoba0728/PgBase/internal/jsvm"
	"github.com/yakisoba0728/PgBase/internal/lifecycle"
	"github.com/yakisoba0728/PgBase/internal/mailer"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/recordops"
	"github.com/yakisoba0728/PgBase/internal/userauth"
)

type extensionBridge struct {
	records            *recordops.Service
	files              *filestore.Service
	mailer             mailer.Sender
	logger             *slog.Logger
	hooks              *HookRegistry
	templates          *TemplateRegistry
	database           *TrustedDatabase
	objects            *ExtensionObjects
	hostPolicy         *extensionHostPolicy
	appControl         *extensionAppControl
	authMail           authMailService
	authAPI            authAPIService
	requestLog         *observability.RequestLog
	maximumOutputBytes int
}

type authMailService interface {
	GetAuthRecord(context.Context, uuid.UUID, uuid.UUID) (userauth.AuthRecord, error)
	AdminRequestPasswordReset(context.Context, uuid.UUID) error
	AdminRequestVerification(context.Context, uuid.UUID) error
	AdminRequestEmailChange(context.Context, uuid.UUID, string) error
	AdminSendRecordOTP(context.Context, uuid.UUID, uuid.UUID, string, string) error
	AdminSendRecordAuthAlert(context.Context, uuid.UUID, string) error
}

type authAPIService interface {
	ResolveAuthCollection(context.Context, string) (userauth.AuthCollection, error)
	ResolveAuthRecordID(context.Context, uuid.UUID, string) (uuid.UUID, error)
	GetVisibleAuthRecord(context.Context, uuid.UUID, uuid.UUID) (userauth.AuthRecord, error)
	GetAuthorizedAuthRecord(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) (userauth.AuthRecord, error)
	IssueAuthResponseSession(context.Context, uuid.UUID, uuid.UUID, string) (userauth.Session, error)
}

type extensionHost struct {
	bridge           *extensionBridge
	principal        identity.Subject
	requestID        string
	origin           string
	valid            bool
	hookEvent        string
	authorityContext context.Context
	fileMu           sync.Mutex
	fileHandles      map[uuid.UUID]extensionFileHandle
	fileBytesRead    int64
	objectMu         sync.Mutex
	objectHandles    map[uuid.UUID]io.ReadCloser
	objectWriters    map[uuid.UUID]extensionObjectWriter
	multipartFiles   map[uuid.UUID]extensionObjectWriter
	objectBytesRead  int64
	namespace        string
	multipart        multipartFieldOpener
	bypassHooks      bool
	databaseMu       sync.Mutex
	databaseTx       pgx.Tx
	databaseToken    uuid.UUID
	recordOutcome    *recordops.TransactionOutcome
	objectTx         *extensionObjectTransactionState
	inputPreparer    *javaScriptRouteBody
	servedObject     *extensionServedObject
}

type extensionServedObject struct{ key, name, path string }

func (host *extensionHost) takeServedObject() *extensionServedObject {
	host.objectMu.Lock()
	defer host.objectMu.Unlock()
	value := host.servedObject
	host.servedObject = nil
	return value
}

// multipartFieldOpener is an invocation-local, opaque source for a parsed
// multipart field. It deliberately exposes no Request, filesystem path, or
// credentials to JavaScript. Every call returns a new reader and the caller
// context cancels the copy that consumes it.
type multipartFieldOpener interface {
	OpenMultipartField(context.Context, string) (name string, contentType string, size int64, body io.ReadCloser, err error)
}

func (bridge *extensionBridge) forRequest(ctx context.Context) jsvm.Host {
	return bridge.forRouteRequest(ctx, nil)
}

func (bridge *extensionBridge) forRouteRequest(ctx context.Context, body *javaScriptRouteBody) *extensionHost {
	principal, requestID, ok := api.ExtensionRequestContext(ctx)
	return &extensionHost{bridge: bridge, principal: principal, requestID: requestID, valid: ok, authorityContext: ctx, multipart: body, inputPreparer: body}
}

func (host *extensionHost) PrepareInput(ctx context.Context, input json.RawMessage, bodyLimit int64) (json.RawMessage, error) {
	if host == nil || host.inputPreparer == nil {
		return input, nil
	}
	return host.inputPreparer.PrepareInput(ctx, input, bodyLimit)
}

func namespacedHost(host jsvm.Host, namespace string) jsvm.Host {
	if value, ok := host.(*extensionHost); ok {
		value.namespace = namespace
	}
	return host
}

func (bridge *extensionBridge) forSubject(principal identity.Subject, requestID string) jsvm.Host {
	return &extensionHost{bridge: bridge, principal: principal, requestID: requestID, valid: principal.Valid() && requestID != ""}
}

func (bridge *extensionBridge) forHook(ctx context.Context, event string) jsvm.Host {
	host := bridge.forRequest(ctx).(*extensionHost)
	host.hookEvent = event
	return host
}

func (host *extensionHost) Call(ctx context.Context, method string, input json.RawMessage) (json.RawMessage, error) {
	if host == nil || host.bridge == nil || !host.valid {
		return nil, extensionError("extension_context_unavailable", errors.New("request admission context is unavailable"))
	}
	if (method == "app-control.databaseTransaction" || method == "app-control.databaseExec") && host.bridge.database == nil {
		return nil, extensionError("database_unavailable", errors.New("trusted database access is disabled"))
	}
	// Transaction finalization waits for all transaction-bound operations.
	// It must not register itself as one of those operations.
	if method == "app-control.databaseCommit" || method == "app-control.databaseRollback" {
		return host.callAppControl(ctx, method, input)
	}
	operationContext, cleanup, err := host.operationContext(ctx)
	if err != nil {
		return nil, extensionError("extension_context_expired", err)
	}
	defer cleanup()
	// An object reader is consumed by later host calls in the same JS
	// invocation. Its context must therefore be the invocation context, not
	// the short-lived operation context that is released after open returns.
	if method == "files.open" {
		return host.callFiles(extensionStorageContext{Context: ctx, values: operationContext}, method, input)
	}
	if method == "objects.open" || method == "filesystem.open" {
		var request struct{ Key string }
		if err := decodeExtensionInput(input, &request); err != nil {
			return nil, err
		}
		return host.openObjectHandle(operationContext, ctx, request.Key)
	}
	return host.dispatch(operationContext, method, input)
}

func reentersHook(event, method string) bool {
	switch method {
	case "records.create", "records.update", "records.delete", "records.batch":
		return strings.HasPrefix(event, "record.")
	case "mail.send":
		return strings.HasPrefix(event, "mail.")
	case "files.upload", "files.delete":
		return strings.HasPrefix(event, "file.")
	default:
		return false
	}
}

// Only these local methods are exact aliases. Writes, ranged reads and
// streaming readers have distinct contracts and keep their own handlers.
var localMethodAliases = map[string]string{
	"filesystem.localStat":      "os.stat",
	"filesystem.localRead":      "os.readFile",
	"filesystem.localReadDir":   "os.readDir",
	"filesystem.localWalk":      "os.walk",
	"filesystem.localRemove":    "os.remove",
	"filesystem.localRemoveAll": "os.removeAll",
}

func (host *extensionHost) dispatch(ctx context.Context, method string, input json.RawMessage) (json.RawMessage, error) {
	if mapped, ok := localMethodAliases[method]; ok {
		method = mapped
	}
	if strings.HasPrefix(method, "log.") {
		return host.callLog(ctx, method, input)
	}
	if reentersHook(host.hookEvent, method) {
		return nil, extensionError("js_reentrant_operation", errors.New("hook cannot reenter its mutating operation family"))
	}
	if strings.HasPrefix(method, "app-control.") {
		return host.callAppControl(ctx, method, input)
	}
	if method == "hooks-bypass.collectionSaveNoValidate" {
		return host.callAppControl(ctx, "app-control.collectionSaveNoValidate", input)
	}
	if method == "hooks-bypass.modelSaveNoValidate" {
		if host.principal.Kind != identity.Administrator {
			return nil, extensionError("hooks_bypass_denied", errors.New("record validation bypass requires administrator authority"))
		}
		return host.callAppRecords(ctx, "app.model.save", input)
	}
	switch method {
	case "filesystem.localServe":
		return host.selectLocalFile(input)
	case "filesystem.localCreateThumb":
		return host.callLocalCreateThumb(ctx, input)
	case "apis.recordAuthResponse", "apis.enrichRecord", "apis.enrichRecords":
		return host.callAuthAPI(ctx, method, input)
	case "authMail.send":
		return host.callAuthMail(ctx, input)
	case "app.record.query", "app.record.findByID", "app.record.findByFilter",
		"app.record.findFirstByFilter", "app.record.findByIds", "app.record.findAll",
		"app.record.findFirstByData", "app.record.count", "app.record.canAccess",
		"app.record.expand", "app.record.expandMany", "app.model.query",
		"app.model.save", "app.model.delete", "app.model.validate":
		return host.callAppRecords(ctx, method, input)
	case "app.log.query", "app.log.find", "app.log.stats", "app.log.deleteOld":
		return host.callAppQueries(ctx, method, input)
	case "app.collection.get", "app.collection.cachedGet", "app.collection.list",
		"app.collection.nameUnique", "app.collection.references", "app.authAux.list",
		"app.authAux.delete", "app.authAux.query", "app.authAux.deleteScope",
		"app.authRecord.token", "app.authRecord.email":
		return host.callAppCatalogAuthAux(ctx, method, input)
	case "records.list", "records.get", "records.create", "records.update", "records.delete", "records.batch":
		return host.callRecords(ctx, method, input)
	case "mail.send":
		return host.callMail(ctx, input)
	case "files.list", "files.upload", "files.delete", "files.token", "files.read", "files.readChunk", "files.close":
		return host.callFiles(ctx, method, input)
	case "template.render":
		return host.renderTemplate(input)
	case "database.transaction":
		return host.callDatabase(ctx, input)
	case "objects.read", "objects.write", "objects.delete",
		"objects.list", "objects.copy", "objects.readChunk",
		"objects.close", "objects.beginWrite", "objects.writeChunk",
		"objects.commit", "objects.abort", "objects.fileFromMultipart",
		"objects.commitMultipart":
		return host.callObjects(ctx, method, input)
	case "host.filesystem.read", "host.filesystem.write",
		"host.os.stat", "host.os.readDir", "host.os.mkdir", "host.os.rename", "host.os.remove", "host.os.cmd",
		"http.send", "os.rootPath", "filesystem.localPath", "os.args", "os.getenv", "os.exit", "os.tempDir",
		"os.stat", "os.readFile", "os.writeFile", "os.readDir", "os.glob", "os.walk", "os.walkDir",
		"os.truncate", "os.getwd", "os.mkdir", "os.mkdirAll", "os.rename", "os.remove", "os.removeAll", "os.cmd",
		"filesystem.local", "filesystem.localWrite", "filesystem.localCopy", "filesystem.localReadRange",
		"filesystem.fileFromPath", "filesystem.fileFromBytes", "filesystem.fileFromURL":
		if host.bridge.hostPolicy == nil {
			return nil, extensionError("compatibility_unavailable", errors.New("JavaScript host policy unavailable"))
		}
		return host.bridge.hostPolicy.call(ctx, method, input)
	case "filesystem.read", "filesystem.write", "filesystem.delete",
		"filesystem.list", "filesystem.copy", "filesystem.readChunk",
		"filesystem.close", "filesystem.beginWrite", "filesystem.writeChunk",
		"filesystem.commit", "filesystem.abort", "filesystem.fileFromMultipart",
		"filesystem.commitMultipart", "filesystem.attributes", "filesystem.exists",
		"filesystem.deletePrefix", "filesystem.serve", "filesystem.createThumb":
		return host.callObjects(ctx, "objects."+strings.TrimPrefix(method, "filesystem."), input)
	case "hooks-bypass.begin":
		if host.principal.Kind != identity.Administrator || host.bypassHooks {
			return nil, extensionError("hooks_bypass_denied", errors.New("hook bypass requires administrator authority and a single active scope"))
		}
		host.bypassHooks = true
		return json.RawMessage(`{"active":true}`), nil
	case "hooks-bypass.end":
		if !host.bypassHooks {
			return nil, extensionError("hooks_bypass_denied", errors.New("hook bypass scope is not active"))
		}
		host.bypassHooks = false
		return json.RawMessage(`{"active":false}`), nil
	default:
		return nil, extensionError("unsupported_operation", errors.New("unsupported extension operation"))
	}
}

func (host *extensionHost) renderTemplate(input json.RawMessage) (json.RawMessage, error) {
	if host.bridge.templates == nil {
		return nil, extensionError("template_unavailable", errors.New("template registry is unavailable"))
	}
	var request struct {
		Name string          `json:"name"`
		Data json.RawMessage `json:"data"`
	}
	if err := decodeExtensionInput(input, &request); err != nil {
		return nil, err
	}
	output, err := host.bridge.templates.renderJSON(request.Name, request.Data)
	if err != nil {
		return nil, extensionError("template_render_failed", err)
	}
	return json.Marshal(map[string]string{"output": output})
}

type authMailCollectionLookup interface {
	GetAuthCollection(context.Context, string) (userauth.AuthCollection, error)
}

func (host *extensionHost) resolveAuthMailCollection(ctx context.Context, value string) (uuid.UUID, error) {
	if id, err := uuid.Parse(value); err == nil {
		return id, nil
	}
	lookup, ok := host.bridge.authMail.(authMailCollectionLookup)
	if !ok {
		return uuid.Nil, errors.New("auth mail collection lookup unavailable")
	}
	collection, err := lookup.GetAuthCollection(ctx, strings.TrimSpace(value))
	if err != nil {
		return uuid.Nil, err
	}
	return collection.ID, nil
}

func (host *extensionHost) callAuthMail(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if host.bridge.authMail == nil {
		return nil, extensionError("auth_mail_unavailable", nil)
	}
	var r struct {
		Kind       string          `json:"kind"`
		Collection string          `json:"collection"`
		RecordID   string          `json:"recordId"`
		NewEmail   string          `json:"newEmail"`
		OTPID      string          `json:"otpId"`
		OTPPass    string          `json:"otpPass"`
		AlertInfo  json.RawMessage `json:"alertInfo"`
	}
	if err := decodeExtensionInput(raw, &r); err != nil {
		return nil, extensionError("invalid_auth_mail_request", err)
	}
	id, err := requiredUUID(r.RecordID)
	if err != nil {
		return nil, extensionError("invalid_auth_mail_request", err)
	}
	realm, err := host.resolveAuthMailCollection(ctx, r.Collection)
	if err != nil || host.bridge.hostPolicy == nil || !host.bridge.hostPolicy.authMailCollections[realm] {
		return nil, extensionError("permission_denied", errors.New("auth mail collection is not operator-authorized"))
	}
	_, err = host.bridge.authMail.GetAuthRecord(ctx, realm, id)
	if err != nil {
		return nil, mapExtensionError(err)
	}
	noExtra := func() bool { return r.NewEmail == "" && r.OTPID == "" && r.OTPPass == "" && len(r.AlertInfo) == 0 }
	switch r.Kind {
	case "changeEmail":
		if strings.TrimSpace(r.NewEmail) == "" || r.OTPID != "" || r.OTPPass != "" || len(r.AlertInfo) != 0 {
			return nil, extensionError("invalid_auth_mail_request", errors.New("change email requires newEmail only"))
		}
		err = host.bridge.authMail.AdminRequestEmailChange(ctx, id, r.NewEmail)
	case "passwordReset":
		if !noExtra() {
			return nil, extensionError("invalid_auth_mail_request", errors.New("password reset has no extra arguments"))
		}
		err = host.bridge.authMail.AdminRequestPasswordReset(ctx, id)
	case "verification":
		if !noExtra() {
			return nil, extensionError("invalid_auth_mail_request", errors.New("verification has no extra arguments"))
		}
		err = host.bridge.authMail.AdminRequestVerification(ctx, id)
	case "authAlert":
		if r.NewEmail != "" || r.OTPID != "" || r.OTPPass != "" || len(r.AlertInfo) == 0 || !json.Valid(r.AlertInfo) {
			return nil, extensionError("invalid_auth_mail_request", errors.New("auth alert requires alert info only"))
		}
		err = host.bridge.authMail.AdminSendRecordAuthAlert(ctx, id, string(r.AlertInfo))
	case "otp":
		if r.NewEmail != "" || len(r.AlertInfo) != 0 || strings.TrimSpace(r.OTPID) == "" || strings.TrimSpace(r.OTPPass) == "" {
			return nil, extensionError("invalid_auth_mail_request", errors.New("OTP requires otpId and otpPass only"))
		}
		err = host.bridge.authMail.AdminSendRecordOTP(ctx, realm, id, r.OTPID, r.OTPPass)
	default:
		return nil, extensionError("invalid_auth_mail_request", nil)
	}
	return marshalExtensionResult(map[string]bool{"sent": true}, err)
}

// callAppRecords is the PocketBase-shaped adapter.  It is intentionally only
// a mapper: recordops remains the sole place that evaluates collection rules,
// validates fields, assigns IDs and owns transactions.
func (host *extensionHost) callAppRecords(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	if method == "app.record.query" {
		var request struct {
			Collection string          `json:"collection"`
			Filter     json.RawMessage `json:"filter"`
			Sort       string          `json:"sort"`
			Limit      int             `json:"limit"`
		}
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, extensionError("invalid_record_request", err)
		}
		filter, err := compileExtensionDBX(request.Filter)
		if err != nil {
			return nil, extensionError("invalid_record_query", err)
		}
		encoded, _ := json.Marshal(extensionRecordRequest{Collection: request.Collection, Filter: filter, Sort: request.Sort, Limit: request.Limit})
		return host.callRecords(ctx, "records.list", encoded)
	}
	if method == "app.record.findByIds" || method == "app.record.findAll" || method == "app.record.findFirstByData" || method == "app.record.count" || method == "app.record.canAccess" || method == "app.record.expand" || method == "app.record.expandMany" {
		var request extensionAppQueryRequest
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, extensionError("invalid_record_request", err)
		}
		return host.callAppRecordQuery(ctx, method, request)
	}
	switch method {
	case "app.record.query", "app.record.findByFilter", "app.record.findFirstByFilter", "app.model.query":
		var request extensionRecordRequest
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, extensionError("invalid_record_request", err)
		}
		if method == "app.record.findFirstByFilter" {
			request.Limit = 1
		}
		encoded, _ := json.Marshal(request)
		return host.callRecords(ctx, "records.list", encoded)
	case "app.record.findByID":
		return host.callRecords(ctx, "records.get", raw)
	case "app.model.save":
		var request extensionRecordRequest
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, extensionError("invalid_record_request", err)
		}
		encoded, _ := json.Marshal(request)
		operation, method := "create", "records.create"
		if request.ID != "" {
			operation, method = "update", "records.update"
		}
		return host.runAppModelMutation(ctx, operation, request, func() (json.RawMessage, error) { return host.callRecords(ctx, method, encoded) })
	case "app.model.delete":
		var request extensionRecordRequest
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, extensionError("invalid_record_request", err)
		}
		return host.runAppModelMutation(ctx, "delete", request, func() (json.RawMessage, error) { return host.callRecords(ctx, "records.delete", raw) })
	case "app.model.validate":
		var request extensionRecordRequest
		if err := decodeExtensionInput(raw, &request); err != nil {
			return nil, extensionError("invalid_record_request", err)
		}
		err := host.bridge.records.Validate(ctx, recordops.ValidateRequest{Principal: host.principal, RequestID: host.requestID, Collection: request.Collection, PublicID: request.ID, Input: request.Input})
		return marshalExtensionResult(map[string]bool{"valid": err == nil}, err)
	}
	return nil, extensionError("unsupported_operation", nil)
}

func (host *extensionHost) runAppModelMutation(ctx context.Context, operation string, model any, execute func() (json.RawMessage, error)) (json.RawMessage, error) {
	if host.bridge.appControl == nil || host.bridge.appControl.app == nil {
		return nil, extensionError("app_control_unavailable", errors.New("application lifecycle unavailable"))
	}
	host.databaseMu.Lock()
	outcome := host.recordOutcome
	host.databaseMu.Unlock()
	event := &ModelMutationEvent{Operation: operation, Model: model, outcome: outcome}
	var output json.RawMessage
	err := host.bridge.appControl.app.RunModelMutation(ctx, event, func(context.Context, *ModelMutationEvent) error {
		var err error
		output, err = execute()
		if err == nil {
			event.Result = json.RawMessage(output)
		}
		return err
	})
	return output, err
}

func (host *extensionHost) operationContext(caller context.Context) (context.Context, func(), error) {
	if caller == nil {
		return nil, func() {}, errors.New("caller context is nil")
	}
	if host == nil || host.authorityContext == nil {
		return caller, func() {}, nil
	}
	if err := host.authorityContext.Err(); err != nil {
		return nil, func() {}, err
	}
	combined, cancel := context.WithCancelCause(caller)
	stop := context.AfterFunc(host.authorityContext, func() {
		cancel(context.Cause(host.authorityContext))
	})
	cleanup := func() {
		stop()
		cancel(nil)
	}
	if err := combined.Err(); err != nil {
		cleanup()
		return nil, func() {}, context.Cause(combined)
	}
	if host.bypassHooks {
		combined = lifecycle.WithoutHooks(combined)
	}
	host.databaseMu.Lock()
	activeTx := host.databaseTx
	activeRecordOutcome := host.recordOutcome
	activeObjectTx := host.objectTx
	if activeObjectTx != nil && !activeObjectTx.acquire() {
		activeObjectTx = nil
	}
	host.databaseMu.Unlock()
	if activeObjectTx != nil {
		previousCleanup := cleanup
		cleanup = func() {
			activeObjectTx.release()
			previousCleanup()
		}
	}
	if activeTx != nil {
		combined = recordops.WithTransactionOutcome(combined, activeTx, activeRecordOutcome)
		if activeObjectTx != nil {
			combined = context.WithValue(combined, extensionObjectTransactionKey{}, activeObjectTx)
		}
	}
	return combined, cleanup, nil
}

func requiredUUID(value string) (uuid.UUID, error) {
	id, err := uuid.Parse(value)
	if err != nil || id == uuid.Nil || id.String() != strings.ToLower(value) {
		return uuid.Nil, errors.New("identifier must be a canonical UUID")
	}
	return id, nil
}

func marshalExtensionResult(value any, err error) (json.RawMessage, error) {
	if err != nil {
		return nil, mapExtensionError(err)
	}
	return json.Marshal(value)
}

type extensionLogRequest struct {
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
}

func (host *extensionHost) callLog(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	var request extensionLogRequest
	if err := decodeExtensionInput(raw, &request); err != nil || request.Message == "" || len(request.Message) > 1024 || len(request.Fields) > 16 {
		return nil, extensionError("invalid_log_request", err)
	}
	attributes := []any{"request_id", host.requestID}
	for name, value := range request.Fields {
		if name == "request_id" || len(name) > 64 || len(value) > 256 || strings.ContainsAny(name+value, "\r\n") {
			return nil, extensionError("invalid_log_request", errors.New("log field is invalid"))
		}
		attributes = append(attributes, name, value)
	}
	logger := host.bridge.logger
	if logger != nil {
		switch method {
		case "log.debug":
			logger.DebugContext(ctx, request.Message, attributes...)
		case "log.warn":
			logger.WarnContext(ctx, request.Message, attributes...)
		case "log.error":
			logger.ErrorContext(ctx, request.Message, attributes...)
		default:
			logger.InfoContext(ctx, request.Message, attributes...)
		}
	}
	return json.RawMessage(`{"logged":true}`), nil
}
