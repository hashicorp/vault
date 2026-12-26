// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: BUSL-1.1

package http

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/http/pprof"
	"net/textproto"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/errwrap"
	"github.com/hashicorp/go-cleanhttp"
	"github.com/hashicorp/go-secure-stdlib/parseutil"
	"github.com/hashicorp/go-secure-stdlib/strutil"
	"github.com/hashicorp/go-sockaddr"
	"github.com/hashicorp/go-uuid"
	"github.com/hashicorp/vault/http/priority"
	"github.com/hashicorp/vault/internalshared/configutil"
	"github.com/hashicorp/vault/internalshared/namespace"
	"github.com/hashicorp/vault/limits"
	"github.com/hashicorp/vault/sdk/helper/consts"
	"github.com/hashicorp/vault/sdk/helper/jsonutil"
	"github.com/hashicorp/vault/sdk/helper/pathmanager"
	"github.com/hashicorp/vault/sdk/logical"
	"github.com/hashicorp/vault/vault"
	gziphandler "github.com/klauspost/compress/gzhttp"
)

const (
	// WrapTTLHeaderName is the name of the header containing a directive to
	// wrap the response
	WrapTTLHeaderName = "X-Vault-Wrap-TTL"

	// WrapFormatHeaderName is the name of the header containing the format to
	// wrap in; has no effect if the wrap TTL is not set
	WrapFormatHeaderName = "X-Vault-Wrap-Format"

	// NoRequestForwardingHeaderName is the name of the header telling Vault
	// not to use request forwarding
	NoRequestForwardingHeaderName = "X-Vault-No-Request-Forwarding"

	// MFAHeaderName represents the HTTP header which carries the credentials
	// required to perform MFA on any path.
	MFAHeaderName = "X-Vault-MFA"

	// canonicalMFAHeaderName is the MFA header value's format in the request
	// headers. Do not alter the casing of this string.
	canonicalMFAHeaderName = "X-Vault-Mfa"

	// PolicyOverrideHeaderName is the header set to request overriding
	// soft-mandatory Sentinel policies.
	PolicyOverrideHeaderName = "X-Vault-Policy-Override"

	VaultIndexHeaderName        = "X-Vault-Index"
	VaultInconsistentHeaderName = "X-Vault-Inconsistent"
	VaultForwardHeaderName      = "X-Vault-Forward"
	VaultInconsistentForward    = "forward-active-node"
	VaultInconsistentFail       = "fail"

	// DefaultMaxRequestSize is the default maximum accepted request size. This
	// is to prevent a denial of service attack where no Content-Length is
	// provided and the server is fed ever more data until it exhausts memory.
	// Can be overridden per listener.
	DefaultMaxRequestSize = 32 * 1024 * 1024

	// VaultSnapshotReadParam is the query parameter sent when Vault should read
	// the data from a loaded snapshot
	VaultSnapshotReadParam = "read_snapshot_id"
	// VaultSnapshotRecoverParam is the query parameter sent when Vault should
	// recover the data from a loaded snapshot
	// Deprecated: use VaultSnapshotRecoverHeader
	VaultSnapshotRecoverParam = "recover_snapshot_id"
	// VaultRecoverSourcePathHeader contains an optional source path
	// to read the data from when performing a recover operation
	VaultRecoverSourcePathHeader = consts.RecoverSourcePathHeader
	// VaultSnapshotRecoverHeader holds the snapshot ID to use for a read, list, or
	// recover from snapshot operation. This replaces the use of query parameters
	// to pass the snapshot ID
	VaultSnapshotRecoverHeader = "X-Vault-Recover-Snapshot-Id"

	// DefaultMaxTokenHeaderSize is the default maximum size in bytes for an
	// authentication token passed in the X-Vault-Token and Authorization: Bearer
	// headers. This is to prevent a denial of service attack via unbounded
	// header values. Can be overridden per listener.
	DefaultMaxTokenHeaderSize = 8 * 1024 // 8 KB

	// CustomMaxJSONDepth specifies the maximum nesting depth of a JSON object.
	// This limit is designed to prevent stack exhaustion attacks from deeply
	// nested JSON payloads, which could otherwise lead to a denial-of-service
	// (DoS) vulnerability. The default value of 300 is intentionally generous
	// to support complex but legitimate configurations, while still providing
	// a safeguard against malicious or malformed input. This value is
	// configurable to accommodate unique environmental requirements.
	CustomMaxJSONDepth = 300

	// CustomMaxJSONStringValueLength defines the maximum allowed length for a single
	// string value within a JSON payload, in bytes. This is a critical defense
	// against excessive memory allocation attacks where a client might send a
	// very large string value to exhaust server memory. The default of 1MB
	// (1024 * 1024 bytes) is chosen to comfortably accommodate large secrets
	// such as private keys, certificate chains, or detailed configuration data,
	// without permitting unbounded allocation. This value is configurable.
	CustomMaxJSONStringValueLength = 1024 * 1024 // 1MB

	// CustomMaxJSONObjectEntryCount sets the maximum number of key-value pairs
	// allowed in a single JSON object. This limit helps mitigate the risk of
	// hash-collision denial-of-service (HashDoS) attacks and prevents general
	// resource exhaustion from parsing objects with an excessive number of
	// entries. A default of 10,000 entries is well beyond the scope of typical
	// Vault secrets or configurations, providing a high ceiling for normal
	// operations while ensuring stability. This value is configurable.
	CustomMaxJSONObjectEntryCount = 10000

	// CustomMaxJSONArrayElementCount determines the maximum number of elements
	// permitted in a single JSON array. This is particularly relevant for API
	// endpoints that can return large lists, such as the result of a `LIST`
	// operation on a secrets engine path. The default limit of 10,000 elements
	// prevents a single request from causing excessive memory consumption. While
	// most environments will fall well below this limit, it is configurable for
	// systems that require handling larger datasets, though pagination is the
	// recommended practice for such cases.
	CustomMaxJSONArrayElementCount = 10000

	// CustomMaxJSONToken sets the maximum total number of tokens (e.g., keys, values,
	// braces, brackets) permitted in a single JSON payload. This limit is a crucial
	// defense against complexity-based denial-of-service (DoS) attacks, where a
	// payload could exhaust CPU and memory with an enormous number of small elements,
	// even while respecting all other individual limits. The default of 500,000
	// tokens provides a robust safeguard against malicious inputs without interfering
	// with legitimate, large-scale API operations. This value is configurable.
	CustomMaxJSONToken = 500000
)

var (
	// Set to false by stub_asset if the ui build tag isn't enabled
	uiBuiltIn = true

	// perfStandbyAlwaysForwardPaths is used to check a requested path against
	// the always forward list
	perfStandbyAlwaysForwardPaths = pathmanager.New()
	alwaysRedirectPaths           = pathmanager.New()
	perMethodAlwaysRedirectPaths  = map[string]*pathmanager.PathManager{}
	websocketPaths                = pathmanager.New()

	injectDataIntoTopRoutes = []string{
		"/v1/sys/audit",
		"/v1/sys/audit/",
		"/v1/sys/audit-hash/",
		"/v1/sys/auth",
		"/v1/sys/auth/",
		"/v1/sys/config/cors",
		"/v1/sys/config/auditing/request-headers/",
		"/v1/sys/config/auditing/request-headers",
		"/v1/sys/capabilities",
		"/v1/sys/capabilities-accessor",
		"/v1/sys/capabilities-self",
		"/v1/sys/ha-status",
		"/v1/sys/key-status",
		"/v1/sys/mounts",
		"/v1/sys/mounts/",
		"/v1/sys/policy",
		"/v1/sys/policy/",
		"/v1/sys/rekey/backup",
		"/v1/sys/rekey/recovery-key-backup",
		"/v1/sys/remount",
		"/v1/sys/rotate",
		"/v1/sys/wrapping/wrap",
	}

	websocketRawPaths = []string{
		"sys/events/subscribe",
	}
	perMethodRedirectRawPaths = map[string][]string{
		http.MethodPost: {"sys/storage/raft/snapshot-load"},
		http.MethodPut:  {"sys/storage/raft/snapshot-load"},
	}
	oidcProtectedPathRegex = regexp.MustCompile(`^identity/oidc/provider/\w(([\w-.]+)?\w)?/userinfo$`)
)

// TokenHeaderMaxBytes returns the http.Server.MaxHeaderBytes value for the
// given listener configuration. A negative CustomMaxTokenHeaderSize disables
// the limit; zero falls back to DefaultMaxTokenHeaderSize.
func TokenHeaderMaxBytes(lnConfig *configutil.Listener) int {
	if lnConfig == nil {
		return DefaultMaxTokenHeaderSize
	}
	switch {
	case lnConfig.CustomMaxTokenHeaderSize < 0:
		// Limit explicitly disabled; leave http.Server.MaxHeaderBytes unset so
		// the stdlib default (1 MB) applies.
		return 0
	case lnConfig.CustomMaxTokenHeaderSize > 0:
		return int(lnConfig.CustomMaxTokenHeaderSize)
	default:
		return DefaultMaxTokenHeaderSize
	}
}

func init() {
	alwaysRedirectPaths.AddPaths([]string{
		"sys/storage/raft/snapshot",
		"sys/storage/raft/snapshot-force",
		"!sys/storage/raft/snapshot-auto/config",
		"!sys/storage/raft/snapshot-auto/snapshot-load",
		"!sys/storage/raft/snapshot-load", // snapshot loading is handled in perMethodAlwaysRedirectPaths
	})
	websocketPaths.AddPaths(websocketRawPaths)
	for method, paths := range perMethodRedirectRawPaths {
		if _, ok := perMethodAlwaysRedirectPaths[method]; !ok {
			perMethodAlwaysRedirectPaths[method] = pathmanager.New()
		}
		perMethodAlwaysRedirectPaths[method].AddPaths(paths)
	}
}

type HandlerAnchor struct{}

func (h HandlerAnchor) Handler(props *vault.HandlerProperties) http.Handler {
	return handler(props)
}

var Handler vault.HandlerHandler = HandlerAnchor{}

type HandlerFunc func(props *vault.HandlerProperties) http.Handler

func (h HandlerFunc) Handler(props *vault.HandlerProperties) http.Handler {
	return h(props)
}

var _ vault.HandlerHandler = HandlerFunc(func(props *vault.HandlerProperties) http.Handler { return nil })

type handlerSettings struct {
	unauthRekey            bool
	unauthGenerateRoot     bool
	unauthDROperationToken bool
}

func getHandlerSettings(core *vault.Core) handlerSettings {
	return handlerSettings{
		unauthRekey:            core.GetEnableUnauthRekey(),
		unauthGenerateRoot:     core.GetEnableUnauthGenerateRoot(),
		unauthDROperationToken: core.GetEnableUnauthDROperationToken(),
	}
}

// handler returns an http.Handler for the API. This can be used on
// its own to mount the Vault API within another web server.
func handler(props *vault.HandlerProperties) http.Handler {
	var l sync.RWMutex
	settings := getHandlerSettings(props.Core)
	hws := handlerWithSettings(props, settings)

	return http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		newSettings := getHandlerSettings(props.Core)

		l.RLock()
		changed := settings != newSettings
		// Create a local copy so that we don't have to hold the lock while
		// running the handler
		myhws := hws
		l.RUnlock()

		if changed {
			l.Lock()
			if settings != newSettings {
				settings = newSettings
				hws = handlerWithSettings(props, settings)
				myhws = hws
			}
			l.Unlock()
		}

		myhws.ServeHTTP(writer, req)
	})
}

func handlerWithSettings(props *vault.HandlerProperties, settings handlerSettings) http.Handler {
	core := props.Core

	// Create the muxer to handle the actual endpoints
	mux := http.NewServeMux()
	var chrootNamespace string
	if props.ListenerConfig != nil {
		chrootNamespace = props.ListenerConfig.ChrootNamespace
	}

	operatorNamespace := ""
	if p := core.OperatorNamespacePath(); p != "" {
		operatorNamespace = namespace.Canonicalize(p)
	}

	var logicalHandler http.Handler
	switch {
	case props.RecoveryMode:
		raw := vault.NewRawBackend(core)
		strategy := vault.GenerateRecoveryTokenStrategy(props.RecoveryToken)
		mux.Handle("/v1/sys/raw/", handleLogicalRecovery(raw, props.RecoveryToken))
		mux.Handle("/v1/sys/generate-recovery-token/attempt", handleSysGenerateRootAttempt(core, strategy))
		mux.Handle("/v1/sys/generate-recovery-token/update", handleSysGenerateRootUpdate(core, strategy))
	default:
		// Handle non-forwarded paths
		mux.Handle("/v1/"+operatorNamespace+"sys/config/state/", handleLogicalNoForward(core, chrootNamespace))
		mux.Handle("/v1/"+operatorNamespace+"sys/host-info", handleLogicalNoForward(core, chrootNamespace))

		mux.Handle("/v1/"+operatorNamespace+"sys/init", handleSysInit(core))
		mux.Handle("/v1/"+operatorNamespace+"sys/seal-status", handleSysSealStatus(core,
			WithRedactClusterName(props.ListenerConfig.RedactClusterName),
			WithRedactVersion(props.ListenerConfig.RedactVersion)))
		mux.Handle("/v1/"+operatorNamespace+"sys/seal-backend-status", handleSysSealBackendStatus(core))
		mux.Handle("/v1/"+operatorNamespace+"sys/seal", handleSysSeal(core))
		mux.Handle("/v1/"+operatorNamespace+"sys/step-down", handleRequestForwarding(core, handleSysStepDown(core)))
		mux.Handle("/v1/"+operatorNamespace+"sys/unseal", handleSysUnseal(core))
		mux.Handle("/v1/"+operatorNamespace+"sys/leader", handleSysLeader(core,
			WithRedactAddresses(props.ListenerConfig.RedactAddresses)))
		mux.Handle("/v1/"+operatorNamespace+"sys/health", handleSysHealth(core,
			WithRedactClusterName(props.ListenerConfig.RedactClusterName),
			WithRedactVersion(props.ListenerConfig.RedactVersion)))
		mux.Handle("/v1/"+operatorNamespace+"sys/monitor", handleLogicalNoForward(core, chrootNamespace))

		// Register generate-root endpoints as unauthenticated handlers only if unauthGenerateRoot is true.
		// When false, these endpoints will be handled by the sys backend as authenticated endpoints.
		if settings.unauthGenerateRoot {
			mux.Handle("/v1/"+operatorNamespace+"sys/generate-root/attempt", handleRequestForwarding(core,
				handleAuditNonLogical(core, handleSysGenerateRootAttempt(core, vault.GenerateStandardRootTokenStrategy))))
			mux.Handle("/v1/"+operatorNamespace+"sys/generate-root/update", handleRequestForwarding(core,
				handleAuditNonLogical(core, handleSysGenerateRootUpdate(core, vault.GenerateStandardRootTokenStrategy))))
		}

		// Register rekey endpoints as unauthenticated handlers only if unauthRekey is true.
		// When false (the default), these endpoints will be handled by the sys backend as authenticated endpoints.
		if settings.unauthRekey {
			mux.Handle("/v1/"+operatorNamespace+"sys/rekey/init", handleRequestForwarding(core, handleSysRekeyInit(core, false)))
			mux.Handle("/v1/"+operatorNamespace+"sys/rekey/update", handleRequestForwarding(core, handleSysRekeyUpdate(core, false)))
			mux.Handle("/v1/"+operatorNamespace+"sys/rekey/verify", handleRequestForwarding(core, handleSysRekeyVerify(core, false)))
			mux.Handle("/v1/"+operatorNamespace+"sys/rekey-recovery-key/init", handleRequestForwarding(core, handleSysRekeyInit(core, true)))
			mux.Handle("/v1/"+operatorNamespace+"sys/rekey-recovery-key/update", handleRequestForwarding(core, handleSysRekeyUpdate(core, true)))
			mux.Handle("/v1/"+operatorNamespace+"sys/rekey-recovery-key/verify", handleRequestForwarding(core, handleSysRekeyVerify(core, true)))
		}

		mux.Handle("/v1/"+operatorNamespace+"sys/storage/raft/bootstrap", handleSysRaftBootstrap(core))
		mux.Handle("/v1/"+operatorNamespace+"sys/storage/raft/join", handleSysRaftJoin(core))
		mux.Handle("/v1/"+operatorNamespace+"sys/internal/ui/feature-flags", handleSysInternalFeatureFlags(core))

		for _, path := range injectDataIntoTopRoutes {
			mux.Handle(path, handleRequestForwarding(core, handleLogicalWithInjector(core, chrootNamespace)))
		}
		mux.Handle("/v1/"+operatorNamespace+"sys/", handleRequestForwarding(core, handleLogical(core, chrootNamespace)))
		logicalHandler = handleRequestForwarding(core, handleLogical(core, chrootNamespace))
		mux.Handle("/v1/", logicalHandler)
		if core.UIEnabled() {
			if uiBuiltIn {
				mux.Handle("/ui/", http.StripPrefix("/ui/", gziphandler.GzipHandler(handleUIHeaders(core, handleUI(http.FileServer(&UIAssetWrapper{FileSystem: assetFS()}))))))
				mux.Handle("/robots.txt", gziphandler.GzipHandler(handleUIHeaders(core, handleUI(http.FileServer(&UIAssetWrapper{FileSystem: assetFS()})))))
			} else {
				mux.Handle("/ui/", handleUIHeaders(core, handleUIStub()))
			}
			mux.Handle("/ui", handleUIRedirect())
			mux.Handle("/", handleUIRedirect())

		}

		// Register metrics path without authentication if enabled
		if props.ListenerConfig != nil && props.ListenerConfig.Telemetry.UnauthenticatedMetricsAccess {
			mux.Handle("/v1/sys/metrics", handleMetricsUnauthenticated(core))
		} else {
			mux.Handle("/v1/sys/metrics", handleLogicalNoForward(core, chrootNamespace))
		}

		if props.ListenerConfig != nil && props.ListenerConfig.Profiling.UnauthenticatedPProfAccess {
			for _, name := range []string{"goroutine", "threadcreate", "heap", "allocs", "block", "mutex"} {
				mux.Handle("/v1/sys/pprof/"+name, pprof.Handler(name))
			}
			mux.Handle("/v1/sys/pprof/", http.HandlerFunc(pprof.Index))
			mux.Handle("/v1/sys/pprof/cmdline", http.HandlerFunc(pprof.Cmdline))
			mux.Handle("/v1/sys/pprof/profile", http.HandlerFunc(pprof.Profile))
			mux.Handle("/v1/sys/pprof/symbol", http.HandlerFunc(pprof.Symbol))
			mux.Handle("/v1/sys/pprof/trace", http.HandlerFunc(pprof.Trace))
		} else {
			mux.Handle("/v1/sys/pprof/", handleLogicalNoForward(core, chrootNamespace))
		}

		if props.ListenerConfig != nil && props.ListenerConfig.InFlightRequestLogging.UnauthenticatedInFlightAccess {
			mux.Handle("/v1/sys/in-flight-req", handleUnAuthenticatedInFlightRequest(core))
		} else {
			mux.Handle("/v1/sys/in-flight-req", handleLogicalNoForward(core, chrootNamespace))
		}
		if settings.unauthDROperationToken {
			entDROperationRoutes(mux, core)
		}
	}

	var baseHandler http.Handler = mux
	if logicalHandler != nil {
		sysPrefix := "/v1/" + operatorNamespace + "sys/"
		baseHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Context().Value(ocspEncodedSlashBypassKey{}) == true &&
				strings.HasPrefix(r.URL.Path, "/v1/") &&
				!strings.HasPrefix(r.URL.Path, "/v1/sys/") &&
				!strings.HasPrefix(r.URL.Path, sysPrefix) {
				logicalHandler.ServeHTTP(w, r)
				return
			}
			mux.ServeHTTP(w, r)
		})
	}

	// Build up a chain of wrapping handlers.
	wrappedHandler := wrapHelpHandler(baseHandler, core)
	wrappedHandler = wrapCORSHandler(wrappedHandler, core)
	wrappedHandler = withRoleRateLimitQuotaWrapping(wrappedHandler, core)
	wrappedHandler = wrapJSONLimitsHandler(wrappedHandler, props)
	wrappedHandler = rateLimitQuotaWrapping(wrappedHandler, core)
	wrappedHandler = entWrapGenericHandler(core, wrappedHandler, props)
	wrappedHandler = wrapMaxRequestSizeHandler(wrappedHandler, props)
	wrappedHandler = wrapTokenHeaderSizeHandler(wrappedHandler, props)
	wrappedHandler = priority.WrapRequestPriorityHandler(wrappedHandler)

	// Add an extra wrapping handler if the DisablePrintableCheck listener
	// setting isn't true that checks for non-printable characters in the
	// request path.
	if !props.DisablePrintableCheck {
		wrappedHandler = cleanhttp.PrintablePathCheckHandler(wrappedHandler, nil)
	}

	// Add an extra wrapping handler if the DisableReplicationStatusEndpoints
	// setting is true that will create a new request with a context that has
	// a value indicating that the replication status endpoints are disabled.
	if props.ListenerConfig != nil && props.ListenerConfig.DisableReplicationStatusEndpoints {
		wrappedHandler = disableReplicationStatusEndpointWrapping(wrappedHandler)
	}

	// Add an extra wrapping handler if any of the Redaction settings are
	// true that will create a new request with a context containing the
	// redaction settings.
	if props.ListenerConfig != nil && (props.ListenerConfig.RedactAddresses || props.ListenerConfig.RedactClusterName || props.ListenerConfig.RedactVersion) {
		wrappedHandler = redactionSettingsWrapping(wrappedHandler, props.ListenerConfig.RedactVersion, props.ListenerConfig.RedactAddresses, props.ListenerConfig.RedactClusterName)
	}

	if props.ListenerConfig != nil && props.ListenerConfig.DisableRequestLimiter {
		wrappedHandler = wrapRequestLimiterHandler(wrappedHandler, props)
	}

	return wrappedHandler
}

type copyResponseWriter struct {
	wrapped    http.ResponseWriter
	statusCode int
	body       *bytes.Buffer
}

// newCopyResponseWriter returns an initialized newCopyResponseWriter
func newCopyResponseWriter(wrapped http.ResponseWriter) *copyResponseWriter {
	w := &copyResponseWriter{
		wrapped:    wrapped,
		body:       new(bytes.Buffer),
		statusCode: 200,
	}
	return w
}

func (w *copyResponseWriter) Header() http.Header {
	return w.wrapped.Header()
}

func (w *copyResponseWriter) Write(buf []byte) (int, error) {
	w.body.Write(buf)
	return w.wrapped.Write(buf)
}

func (w *copyResponseWriter) WriteHeader(code int) {
	w.statusCode = code
	w.wrapped.WriteHeader(code)
}

func handleAuditNonLogical(core *vault.Core, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, origBody, status, err := buildLogicalRequestNoAuth(core.PerfStandby(), core.RouterAccess(), w, r)
		if err != nil || status != 0 {
			respondError(w, status, err)
			return
		}

		r.Body = io.NopCloser(origBody)

		input := &logical.LogInput{
			Request: req,
		}
		err = core.AuditLogger().AuditRequest(r.Context(), input)
		if err != nil {
			respondError(w, status, err)
			return
		}
		cw := newCopyResponseWriter(w)
		h.ServeHTTP(cw, r)
		data := make(map[string]interface{})

		// Refactoring this code, since the returned error was being ignored.
		jsonutil.DecodeJSON(cw.body.Bytes(), &data)

		httpResp := &logical.HTTPResponse{Data: data, Headers: cw.Header()}
		input.Response = logical.HTTPResponseToLogicalResponse(httpResp)
		err = core.AuditLogger().AuditResponse(r.Context(), input)
		if err != nil {
			respondError(w, status, err)
		}
	})
}

// wrapGenericHandler wraps the handler with an extra layer of handler where
// tasks that should be commonly handled for all the requests and/or responses
// are performed.
func wrapGenericHandler(core *vault.Core, h http.Handler, props *vault.HandlerProperties) http.Handler {
	var maxRequestDuration time.Duration
	if props.ListenerConfig != nil {
		maxRequestDuration = props.ListenerConfig.MaxRequestDuration
	}
	if maxRequestDuration == 0 {
		maxRequestDuration = vault.DefaultMaxRequestDuration
	}
	// Swallow this error since we don't want to pollute the logs and we also don't want to
	// return an HTTP error here. This information is best effort.
	hostname, _ := os.Hostname()

	sysPrefix := "/v1/sys/"
	if p := core.OperatorNamespacePath(); p != "" {
		sysPrefix = "/v1/" + namespace.Canonicalize(p) + "sys/"
	}
	var hf func(w http.ResponseWriter, r *http.Request)
	hf = func(w http.ResponseWriter, r *http.Request) {
		// Generate CSP nonce once for this request
		cspNonce, err := generateCSPNonce()
		if err != nil {
			respondError(w, http.StatusInternalServerError, fmt.Errorf("failed to generate CSP nonce: %w", err))
			return
		}

		// This block needs to be here so that upon sending SIGHUP, custom response
		// headers are also reloaded into the handlers.
		var customHeaders map[string][]*logical.CustomHeader
		if props.ListenerConfig != nil {
			la := props.ListenerConfig.Address
			listenerCustomHeaders := core.GetListenerCustomResponseHeaders(la)
			if listenerCustomHeaders != nil {
				customHeaders = listenerCustomHeaders.StatusCodeHeaderMap
			}
		}

		// saving start time for the in-flight requests
		inFlightReqStartTime := time.Now()

		nw := logical.NewStatusHeaderResponseWriter(w, customHeaders, cspNonce)

		// Set the Cache-Control header for all the responses returned
		// by Vault
		nw.Header().Set("Cache-Control", "no-store")

		// Start with the request context and store the CSP nonce
		ctx := r.Context()
		ctx = context.WithValue(ctx, cspNonceContextKey{}, cspNonce)
		var cancelFunc context.CancelFunc
		// Add our timeout, but not for the monitor or events endpoints, as they are streaming
		// Request URL path for sys/monitor looks like /v1/sys/monitor
		// Request URL paths for event subscriptions look like /v1/sys/events/subscribe/{eventType}. Example: /v1/sys/events/subscribe/kv*
		if r.URL.Path == "/v1/sys/monitor" || strings.HasPrefix(r.URL.Path, "/v1/sys/events/subscribe") {
			ctx, cancelFunc = context.WithCancel(ctx)
		} else {
			ctx, cancelFunc = context.WithTimeout(ctx, maxRequestDuration)
		}

		ctx = logical.CreateContextOriginalRequestPath(ctx, r.URL.Path)
		r = r.WithContext(ctx)
		r = r.WithContext(namespace.ContextWithNamespace(r.Context(), namespace.RootNamespace))

		// Set some response headers with raft node id (if applicable) and hostname, if available
		if core.RaftNodeIDHeaderEnabled() {
			nodeID := core.GetRaftNodeID()
			if nodeID != "" {
				nw.Header().Set("X-Vault-Raft-Node-ID", nodeID)
			}
		}

		if core.HostnameHeaderEnabled() && hostname != "" {
			nw.Header().Set("X-Vault-Hostname", hostname)
		}

		// Extract the namespace from the header before we modify it
		ns := r.Header.Get(consts.NamespaceHeaderName)

		originalPath := r.URL.Path
		cleanedPath := cleanPath(originalPath)
		ocspBypass := originalPath != cleanedPath && isOCSPGetWithEncodedSlashes(r, sysPrefix)
		if ocspBypass {
			r = r.WithContext(context.WithValue(r.Context(), ocspEncodedSlashBypassKey{}, true))
		}
		switch {
		case originalPath != cleanedPath && !ocspBypass:
			redirectURL := escapeAmbiguousLeadingChar(cleanedPath)
			if r.URL.RawQuery != "" {
				redirectURL += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, redirectURL, http.StatusTemporaryRedirect)
			cancelFunc()
			return
		case strings.HasPrefix(r.URL.Path, "/v1/"):
			// Setting the namespace in the header to be included in the error message
			newR, status, err := adjustRequest(core, props.ListenerConfig, r)
			if status != 0 {
				respondError(nw, status, err)
				cancelFunc()
				return
			}
			r = newR

		case strings.HasPrefix(r.URL.Path, "/ui"), r.URL.Path == "/robots.txt", r.URL.Path == "/":
			// RFC 5785
		case strings.HasPrefix(r.URL.Path, "/.well-known/"):
			perfStandby := core.PerfStandby()
			standby, err := core.Standby()
			if err != nil {
				core.Logger().Warn("error resolving standby status handling .well-known path", "error", err)
			} else if standby && !perfStandby {
				// Standby nodes, not performance standbys, don't start plugins
				// so registration can not happen, instead redirect to active
				respondStandby(core, w, r)
				cancelFunc()
				return
			} else {
				redir, err := core.GetWellKnownRedirect(r.Context(), r.URL.Path)
				if err != nil {
					core.Logger().Warn("error resolving potential API redirect", "error", err)
				} else {
					if redir != "" {
						newReq := r.Clone(ctx)
						// Save the original path for audit logging.
						newReq.RequestURI = newReq.URL.Path
						newReq.URL.Path = redir
						hf(w, newReq)
						cancelFunc()
						return
					}
				}
			}
			respondError(nw, http.StatusNotFound, nil)
			cancelFunc()
			return
		}

		// The uuid for the request is going to be generated when a logical
		// request is generated. But, here we generate one to be able to track
		// in-flight requests, and use that to update the req data with clientID
		reqIDGen := props.RequestIDGenerator
		if reqIDGen == nil {
			// By default use a UUID
			reqIDGen = uuid.GenerateUUID
		}
		inFlightReqID, err := reqIDGen()
		if err != nil {
			respondError(nw, http.StatusInternalServerError, fmt.Errorf("failed to generate an identifier for the in-flight request"))
		}
		// adding an entry to the context to enable updating in-flight
		// data with ClientID in the logical layer
		r = r.WithContext(context.WithValue(r.Context(), logical.CtxKeyInFlightRequestID{}, inFlightReqID))

		// extracting the client address to be included in the in-flight request
		var clientAddr string
		headers := r.Header[textproto.CanonicalMIMEHeaderKey("X-Forwarded-For")]
		if len(headers) == 0 {
			clientAddr = r.RemoteAddr
		} else {
			clientAddr = headers[0]
		}

		// getting the request method
		requestMethod := r.Method

		// Storing the in-flight requests. Path should include namespace as well
		core.StoreInFlightReqData(
			inFlightReqID,
			vault.InFlightReqData{
				StartTime:        inFlightReqStartTime,
				ReqPath:          r.URL.Path,
				ClientRemoteAddr: clientAddr,
				Method:           requestMethod,
			},
		)
		defer func() {
			// Not expecting this fail, so skipping the assertion check
			core.FinalizeInFlightReqData(inFlightReqID, nw.StatusCode)
		}()

		// Setting the namespace in the header to be included in the error message
		if ns != "" {
			nw.Header().Set(consts.NamespaceHeaderName, ns)
		}

		h.ServeHTTP(nw, r)

		cancelFunc()
	}
	return http.HandlerFunc(hf)
}

type ocspEncodedSlashBypassKey struct{}

// cleanPath is copied directly from net/http/server.go;
// it returns the canonical path for p, eliminating . and .. elements.
func cleanPath(p string) string {
	if p == "" {
		return "/"
	}
	if p[0] != '/' {
		p = "/" + p
	}
	np := path.Clean(p)
	// path.Clean removes trailing slash except for root;
	// put the trailing slash back if necessary.
	if p[len(p)-1] == '/' && np != "/" {
		// Fast path for common case of p being the string we want:
		if len(p) == len(np)+1 && strings.HasPrefix(p, np) {
			np = p
		} else {
			np += "/"
		}
	}
	return np
}

// isOCSPGetWithEncodedSlashes reports whether r is a GET OCSP request whose
// Base64 payload contains percent-encoded slashes (e.g. %2F%2F) that decode to
// consecutive slashes in r.URL.Path, while the wire path and mount prefix are
// already canonical. RFC 6960 Appendix A.1.1 encodes DER OCSP GET requests as
// URL-encoded standard Base64 in the request path.
func isOCSPGetWithEncodedSlashes(r *http.Request, sysPrefix string) bool {
	if r.Method != http.MethodGet {
		return false
	}
	if !strings.HasPrefix(r.URL.Path, "/v1/") ||
		strings.HasPrefix(r.URL.Path, "/v1/sys/") ||
		strings.HasPrefix(r.URL.Path, sysPrefix) {
		return false
	}
	if r.URL.RawPath == "" || cleanPath(r.URL.RawPath) != r.URL.RawPath {
		return false
	}
	prefix, payload, ok := splitOCSPGetPath(r.URL.Path)
	return ok && payload != "" && cleanPath(prefix) == prefix
}

// splitOCSPGetPath finds the earliest /ocsp/ or /unified-ocsp/ marker after
// the mount segment whose trailing payload is non-empty standard Base64.
func splitOCSPGetPath(p string) (prefix, payload string, ok bool) {
	b64Start := len(p)
	for b64Start > 0 && isStandardBase64Byte(p[b64Start-1]) {
		b64Start--
	}

	bestSplit := -1
	for _, marker := range []string{"/ocsp/", "/unified-ocsp/"} {
		for offset := len("/v1/"); offset < len(p); {
			idx := strings.Index(p[offset:], marker)
			if idx < 0 {
				break
			}
			splitAt := offset + idx + len(marker)
			if splitAt >= b64Start && splitAt < len(p) {
				if bestSplit == -1 || splitAt < bestSplit {
					bestSplit = splitAt
				}
				break
			}
			offset += idx + 1
		}
	}
	if bestSplit == -1 {
		return "", "", false
	}
	return p[:bestSplit], p[bestSplit:], true
}

func isStandardBase64Byte(c byte) bool {
	return (c >= 'A' && c <= 'Z') ||
		(c >= 'a' && c <= 'z') ||
		(c >= '0' && c <= '9') ||
		c == '+' || c == '/' || c == '='
}

func WrapForwardedForHandler(h http.Handler, l *configutil.Listener) http.Handler {
	rejectNotPresent := l.XForwardedForRejectNotPresent
	hopSkips := l.XForwardedForHopSkips
	authorizedAddrs := l.XForwardedForAuthorizedAddrs
	rejectNotAuthz := l.XForwardedForRejectNotAuthorized
	clientCertHeader := l.XForwardedForClientCertHeader
	clientCertHeaderDecoders := l.XForwardedForClientCertHeaderDecoders
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers, headersOK := r.Header[textproto.CanonicalMIMEHeaderKey("X-Forwarded-For")]
		if !headersOK || len(headers) == 0 {
			if !rejectNotPresent {
				h.ServeHTTP(w, r)
				return
			}
			respondError(w, http.StatusBadRequest, fmt.Errorf("missing x-forwarded-for header and configured to reject when not present"))
			return
		}

		host, port, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			// If not rejecting treat it like we just don't have a valid
			// header because we can't do a comparison against an address we
			// can't understand
			if !rejectNotPresent {
				h.ServeHTTP(w, r)
				return
			}
			respondError(w, http.StatusBadRequest, fmt.Errorf("error parsing client hostport: %w", err))
			return
		}

		addr, err := sockaddr.NewIPAddr(host)
		if err != nil {
			// We treat this the same as the case above
			if !rejectNotPresent {
				h.ServeHTTP(w, r)
				return
			}
			respondError(w, http.StatusBadRequest, fmt.Errorf("error parsing client address: %w", err))
			return
		}

		var found bool
		for _, authz := range authorizedAddrs {
			if authz.Contains(addr) {
				found = true
				break
			}
		}
		if !found {
			// If we didn't find it and aren't configured to reject, simply
			// don't trust it
			if !rejectNotAuthz {
				h.ServeHTTP(w, r)
				return
			}
			respondError(w, http.StatusBadRequest, fmt.Errorf("client address not authorized for x-forwarded-for and configured to reject connection"))
			return
		}

		// At this point we have at least one value and it's authorized

		// Split comma separated ones, which are common. This brings it in line
		// to the multiple-header case.
		var acc []string
		for _, header := range headers {
			vals := strings.Split(header, ",")
			for _, v := range vals {
				acc = append(acc, strings.TrimSpace(v))
			}
		}

		indexToUse := int64(len(acc)) - 1 - hopSkips
		if indexToUse < 0 {
			// This is likely an error in either configuration or other
			// infrastructure. We could either deny the request, or we
			// could simply not trust the value. Denying the request is
			// "safer" since if this logic is configured at all there may
			// be an assumption it can always be trusted. Given that we can
			// deny accepting the request at all if it's not from an
			// authorized address, if we're at this point the address is
			// authorized (or we've turned off explicit rejection) and we
			// should assume that what comes in should be properly
			// formatted.
			respondError(w, http.StatusBadRequest, fmt.Errorf("malformed x-forwarded-for configuration or request, hops to skip (%d) would skip before earliest chain link (chain length %d)", hopSkips, len(headers)))
			return
		}

		// check that the chosen address is a valid IP address
		remoteAddr := acc[indexToUse]
		if _, err := sockaddr.NewIPAddr(remoteAddr); err != nil {
			respondError(w, http.StatusBadRequest, fmt.Errorf("malformed x-forwarded-for IP address %s", remoteAddr))
			return
		}
		r.RemoteAddr = net.JoinHostPort(remoteAddr, port)

		// Import the Client Certificate forwarded by the reverse proxy
		// There should be only 1 instance of the header, but looping allows for more flexibility
		clientCertHeaders, clientCertHeadersOK := r.Header[textproto.CanonicalMIMEHeaderKey(clientCertHeader)]
		if clientCertHeadersOK && len(clientCertHeaders) > 0 {
			actions := strings.Split(clientCertHeaderDecoders, ",")
			var client_certs []*x509.Certificate
			for _, header := range clientCertHeaders {
				// Multiple certs should be comma-delimited
				vals := strings.Split(header, ",")
				for _, v := range vals {
					cert, err := decodeAndParse(v, actions)
					if err != nil {
						respondError(w, http.StatusBadRequest, err)
						return
					}
					client_certs = append(client_certs, cert)
				}
			}
			if r.TLS == nil {
				r.TLS = &tls.ConnectionState{
					PeerCertificates: client_certs,
				}
			} else {
				r.TLS.PeerCertificates = append(client_certs, r.TLS.PeerCertificates...)
			}
		}
		h.ServeHTTP(w, r)
	})
}

func decodeAndParse(v string, actions []string) (*x509.Certificate, error) {
	decoded, decodeErr := decodeHeader(v, actions, url.PathUnescape)
	cert, parseErr := x509.ParseCertificate([]byte(decoded))

	if cert != nil {
		return cert, nil
	}

	if strutil.StrListContains(actions, "URL") {
		decoded, decodeErr = decodeHeader(v, actions, url.QueryUnescape)
		cert, parseErr = x509.ParseCertificate([]byte(decoded))
	}
	if decodeErr != nil {
		return nil, decodeErr
	}
	if parseErr != nil {
		return nil, fmt.Errorf("failed to parse the client certificate: %w", parseErr)
	}
	return cert, nil
}

var errDecodeDer = fmt.Errorf("failed to convert the client certificate to DER format")

func decodeHeader(v string, actions []string, urlUnescaper func(string) (string, error)) (string, error) {
	for _, action := range actions {
		switch action {
		case "URL":
			decoded, err := urlUnescaper(v)
			if err != nil {
				return "", fmt.Errorf("failed to url unescape the client certificate: %w", err)
			}
			v = decoded
		case "BASE64":
			// Support RFC 9440/8941 Structured Headers byte sequence values (":MIIC...==:").
			// If the value is wrapped in leading/trailing colons, unwrap before decoding.
			base64Value := v
			if len(v) >= 2 && v[0] == ':' && v[len(v)-1] == ':' {
				base64Value = v[1 : len(v)-1]
			}

			decoded, err := base64.StdEncoding.DecodeString(base64Value)
			if err != nil {
				return "", fmt.Errorf("failed to base64 decode the client certificate: %w", err)
			}
			v = string(decoded[:])
		case "DER":
			decoded, _ := pem.Decode([]byte(v))
			if decoded == nil {
				return "", errDecodeDer
			}
			v = string(decoded.Bytes[:])
		default:
			return "", fmt.Errorf("unknown decode option specified: %s", action)
		}
	}
	return v, nil
}

// generateCSPNonce generates a cryptographically secure random nonce for CSP
func generateCSPNonce() (string, error) {
	nonceBytes := make([]byte, 16)
	if _, err := rand.Read(nonceBytes); err != nil {
		return "", fmt.Errorf("failed to generate CSP nonce: %w", err)
	}
	return base64.StdEncoding.EncodeToString(nonceBytes), nil
}

func handleUIHeaders(core *vault.Core, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		header := w.Header()

		userHeaders, err := core.UIHeaders()
		if err != nil {
			respondError(w, http.StatusInternalServerError, err)
			return
		}

		// Retrieve CSP nonce from request context (generated in wrapGenericHandler)
		nonce, ok := req.Context().Value(cspNonceContextKey{}).(string)
		if !ok || nonce == "" {
			// Fallback: generate a new nonce if not found in context
			nonce, err = generateCSPNonce()
			if err != nil {
				respondError(w, http.StatusInternalServerError, err)
				return
			}
		}

		for k := range userHeaders {
			v := userHeaders.Get(k)
			if k == "Content-Security-Policy" {
				v = logical.MergeNonceIntoCSP(v, nonce, "style-src")
			}
			header.Set(k, v)
		}

		h.ServeHTTP(w, req)
	})
}

// cspNonceContextKey is used to store the CSP nonce in the request context
type cspNonceContextKey struct{}

func handleUI(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// The fileserver handler strips trailing slashes and does a redirect.
		// We don't want the redirect to happen so we preemptively trim the slash
		// here.
		req.URL.Path = strings.TrimSuffix(req.URL.Path, "/")

		// For relevant HTML requests, wrap the response writer to inject the nonce
		hasExtension := strings.Contains(req.URL.Path, ".")
		if !hasExtension {
			nonce, ok := req.Context().Value(cspNonceContextKey{}).(string)
			if ok && nonce != "" {
				nrw := &nonceResponseWriter{
					ResponseWriter: w,
					nonce:          nonce,
				}
				h.ServeHTTP(nrw, req)
				// Flush the buffered content after the handler completes
				nrw.flush()
				return
			}
		}

		h.ServeHTTP(w, req)
	})
}

// nonceResponseWriter wraps http.ResponseWriter to inject CSP nonce into HTML
type nonceResponseWriter struct {
	http.ResponseWriter
	nonce       string
	wroteHeader bool
	buf         bytes.Buffer
}

func (nrw *nonceResponseWriter) Write(b []byte) (int, error) {
	if !nrw.wroteHeader {
		nrw.WriteHeader(http.StatusOK)
	}

	// Buffer the content
	nrw.buf.Write(b)
	return len(b), nil
}

func (nrw *nonceResponseWriter) WriteHeader(statusCode int) {
	if nrw.wroteHeader {
		return
	}
	nrw.wroteHeader = true
	nrw.ResponseWriter.WriteHeader(statusCode)
}

func (nrw *nonceResponseWriter) flush() {
	// Inject nonce into buffered content
	htmlContent := nrw.buf.String()
	if htmlContent != "" && nrw.nonce != "" {
		nonceMetaTag := fmt.Sprintf(`<meta name="csp-nonce" content="%s">`, nrw.nonce)
		htmlContent = strings.Replace(htmlContent, "<head>", "<head>\n    "+nonceMetaTag, 1)
	}

	// Write the modified content
	nrw.ResponseWriter.Write([]byte(htmlContent))
}

func handleUIStub() http.Handler {
	stubHTML := `
	<!DOCTYPE html>
	<html>
	<style>
	body {
	color: #1F2124;
	font-family: system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", "Roboto", "Oxygen", "Ubuntu", "Cantarell", "Fira Sans", "Droid Sans", "Helvetica Neue", sans-serif;
	}

	.wrapper {
	display: flex;
	justify-content: center;
	align-items: center;
	height: 500px;
	}

	.content ul {
	line-height: 1.5;
	}

	a {
	color: #1563ff;
	text-decoration: none;
	}

	.header {
	display: flex;
	color: #6a7786;
	align-items: center;
	}

	.header svg {
	padding-right: 12px;
	}

	.alert {
	transform: scale(0.07);
	fill: #6a7786;
	}

	h1 {
	font-weight: 500;
	}

	p {
	margin-top: 0px;
	}
	</style>
	<div class="wrapper">
	<div class="content">
	<div class="header">
	<svg width="36px" height="36px" viewBox="0 0 36 36" xmlns="http://www.w3.org/2000/svg">
	<path class="alert" d="M476.7 422.2L270.1 72.7c-2.9-5-8.3-8.7-14.1-8.7-5.9 0-11.3 3.7-14.1 8.7L35.3 422.2c-2.8 5-4.8 13-1.9 17.9 2.9 4.9 8.2 7.9 14 7.9h417.1c5.8 0 11.1-3 14-7.9 3-4.9 1-13-1.8-17.9zM288 400h-64v-48h64v48zm0-80h-64V176h64v144z"/>
	</svg>
	<h1>Vault UI is not available in this binary.</h1>
	</div>
	<p>To get Vault UI do one of the following:</p>
	<ul>
	<li><a href="https://www.vaultproject.io/downloads.html">Download an official release</a></li>
	<li>Run <code>make bin</code> to create your own release binaries.
	<li>Run <code>make dev-ui</code> to create a development binary with the UI.
	</ul>
	</div>
	</div>
	</html>
	`
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Write([]byte(stubHTML))
	})
}

func handleUIRedirect() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/ui/", http.StatusTemporaryRedirect)
	})
}

type UIAssetWrapper struct {
	FileSystem http.FileSystem
}

func (fsw *UIAssetWrapper) Open(name string) (http.File, error) {
	file, err := fsw.FileSystem.Open(name)
	if err == nil {
		return file, nil
	}
	// serve index.html instead of 404ing
	if errors.Is(err, fs.ErrNotExist) {
		file, err := fsw.FileSystem.Open("index.html")
		return file, err
	}
	return nil, err
}

func parseQuery(values url.Values) map[string]interface{} {
	data := map[string]interface{}{}
	for k, v := range values {
		// Skip the help key as this is a reserved parameter
		if k == "help" {
			continue
		}

		switch {
		case len(v) == 0:
		case len(v) == 1:
			data[k] = v[0]
		default:
			data[k] = v
		}
	}

	if len(data) > 0 {
		return data
	}
	return nil
}

func parseJSONRequest(perfStandby bool, r *http.Request, w http.ResponseWriter, out interface{}) (io.ReadCloser, error) {
	// Limit the maximum number of bytes to MaxRequestSize to protect
	// against an indefinite amount of data being read.
	reader := r.Body

	var origBody io.ReadWriter

	if perfStandby {
		// Since we're checking PerfStandby here we key on origBody being nil
		// or not later, so we need to always allocate so it's non-nil
		origBody = new(bytes.Buffer)
		reader = io.NopCloser(io.TeeReader(reader, origBody))
	}
	err := jsonutil.DecodeJSONFromReader(reader, out)
	if err != nil && err != io.EOF {
		return nil, fmt.Errorf("failed to parse JSON input: %w", err)
	}
	if origBody != nil {
		return io.NopCloser(origBody), err
	}
	return nil, err
}

// parseFormRequest parses values from a form POST.
//
// A nil map will be returned if the format is empty or invalid.
func parseFormRequest(r *http.Request) (map[string]interface{}, error) {
	if err := r.ParseForm(); err != nil {
		return nil, err
	}

	var data map[string]interface{}

	if len(r.PostForm) != 0 {
		data = make(map[string]interface{}, len(r.PostForm))
		for k, v := range r.PostForm {
			switch len(v) {
			case 0:
			case 1:
				data[k] = v[0]
			default:
				// Almost anywhere taking in a string list can take in comma
				// separated values, and really this is super niche anyways
				data[k] = strings.Join(v, ",")
			}
		}
	}

	return data, nil
}

// forwardBasedOnHeaders returns true if the request headers specify that
// we should forward to the active node - either unconditionally or because
// a specified state isn't present locally.
func forwardBasedOnHeaders(core *vault.Core, r *http.Request) (bool, error) {
	rawForward := r.Header.Get(VaultForwardHeaderName)
	if rawForward != "" {
		if !core.AllowForwardingViaHeader() {
			return false, fmt.Errorf("forwarding via header %s disabled in configuration", VaultForwardHeaderName)
		}
		if rawForward == "active-node" {
			core.Logger().Trace("request will be routed based on the 'active-node' header")
			return true, nil
		}
		return false, nil
	}

	rawInconsistent := r.Header.Get(VaultInconsistentHeaderName)
	if rawInconsistent == "" {
		return false, nil
	}

	switch rawInconsistent {
	case VaultInconsistentForward:
		if !core.AllowForwardingViaHeader() {
			return false, fmt.Errorf("forwarding via header %s=%s disabled in configuration",
				VaultInconsistentHeaderName, VaultInconsistentForward)
		}
	default:
		return false, nil
	}

	return core.MissingRequiredState(r.Header.Values(VaultIndexHeaderName), core.PerfStandby()), nil
}

// handleRequestForwarding determines whether to forward a request or not,
// falling back on the older behavior of redirecting the client
func handleRequestForwarding(core *vault.Core, handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Note if the client requested forwarding
		shouldForward, err := forwardBasedOnHeaders(core, r)
		if err != nil {
			respondError(w, http.StatusBadRequest, err)
			return
		}

		// Check if the request requires a snapshot, which is only on the active
		// node
		shouldForward = shouldForward || requiresSnapshot(r)

		// If we are a performance standby we can maybe handle the request.
		if core.PerfStandby() && !shouldForward {
			ns, err := namespace.FromContext(r.Context())
			if err != nil {
				respondError(w, http.StatusBadRequest, err)
				return
			}
			path := trimPath(ns, r.URL.Path)
			if !perfStandbyAlwaysForwardPaths.HasPath(path) && !redirectPath(r.Method, path) {
				handler.ServeHTTP(w, r)
				return
			}
		}

		// Note: in an HA setup, this call will also ensure that connections to
		// the leader are set up, as that happens once the advertised cluster
		// values are read during this function
		isLeader, leaderAddr, _, err := core.Leader()
		if err != nil {
			if err == vault.ErrHANotEnabled {
				// Standalone node, serve request normally
				handler.ServeHTTP(w, r)
				return
			}
			// Some internal error occurred
			respondError(w, http.StatusInternalServerError, err)
			return
		}
		if isLeader {
			// No forwarding needed, we're leader
			handler.ServeHTTP(w, r)
			return
		}
		if leaderAddr == "" {
			respondError(w, http.StatusInternalServerError, fmt.Errorf("local node not active but active cluster node not found"))
			return
		}

		forwardRequest(core, w, r)
	})
}

func forwardRequest(core *vault.Core, w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(vault.IntNoForwardingHeaderName) != "" {
		respondStandby(core, w, r)
		return
	}

	if r.Header.Get(NoRequestForwardingHeaderName) != "" {
		// Forwarding explicitly disabled, fall back to previous behavior
		core.Logger().Debug("handleRequestForwarding: forwarding disabled by client request")
		respondStandby(core, w, r)
		return
	}

	ns, err := namespace.FromContext(r.Context())
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	path := trimPath(ns, r.URL.Path)
	redirect := redirectPath(r.Method, path)
	// websocket paths are special, because they can contain a namespace
	// in front of them. This isn't an issue on perf standbys where the
	// namespace manager will know all the namespaces, so we will have
	// already extracted it from the path. But regular standbys don't have
	// knowledge of the namespaces, so we need
	// to add an extra check
	if !redirect && !core.PerfStandby() {
		for _, websocketPath := range websocketRawPaths {
			if strings.Contains(path, websocketPath) {
				redirect = true
				break
			}
		}
	}
	if redirect {
		core.Logger().Trace("cannot forward request (path included in always redirect paths), falling back to redirection to standby")
		respondStandby(core, w, r)
		return
	}

	// Attempt forwarding the request. If we cannot forward -- perhaps it's
	// been disabled on the active node -- this will return with an
	// ErrCannotForward and we simply fall back
	statusCode, header, retBytes, err := core.ForwardRequest(r)
	if err != nil {
		switch {
		case errors.Is(err, vault.ErrCannotForward):
			core.Logger().Trace("cannot forward request (possibly disabled on active node), falling back to redirection to standby")
		case errors.Is(err, vault.StatusNotHAMember):
			core.Logger().Trace("this node is not a member of the HA cluster", "error", err)
			respondError(w, http.StatusInternalServerError, err)
			return
		default:
			core.Logger().Error("forward request error", "error", err)
		}

		// Fall back to redirection
		respondStandby(core, w, r)
		return
	}

	core.Logger().Trace("request forwarded", "statusCode", statusCode)

	for k, v := range header {
		w.Header()[k] = v
	}

	w.WriteHeader(statusCode)
	w.Write(retBytes)

	logical.IncrementResponseStatusCodeMetric(statusCode)
}

// request is a helper to perform a request and properly exit in the
// case of an error.
func request(core *vault.Core, w http.ResponseWriter, rawReq *http.Request, r *logical.Request) (*logical.Response, bool, bool) {
	lim := &limits.HTTPLimiter{
		Method:      rawReq.Method,
		PathLimited: r.PathLimited,
		LookupFunc:  core.GetRequestLimiter,
	}
	lsnr, ok := lim.Acquire(rawReq.Context())
	if !ok {
		resp := &logical.Response{}
		logical.RespondWithStatusCode(resp, r, http.StatusServiceUnavailable)
		respondError(w, http.StatusServiceUnavailable, limits.ErrCapacity)
		return resp, false, false
	}

	// To guard against leaking RequestListener slots, we should ignore Limiter
	// measurements on panic. OnIgnore will check to see if a RequestListener
	// slot has been acquired and not released, which could happen on
	// recoverable panics.
	defer lsnr.OnIgnore()

	resp, err := core.HandleRequest(rawReq.Context(), r)

	// Do the limiter measurement
	if err != nil {
		lsnr.OnDropped()
	} else {
		lsnr.OnSuccess()
	}

	if r.LastRemoteWAL() > 0 && !core.EntWaitUntilWALShipped(rawReq.Context(), r.LastRemoteWAL()) {
		if resp == nil {
			resp = &logical.Response{}
		}
		resp.AddWarning("Timeout hit while waiting for local replicated cluster to apply primary's write; this client may encounter stale reads of values written during this operation.")
	}

	// We need to rely on string comparison here because the error could be
	// returned from an RPC client call with a non-ReplicatedResponse return
	// value (see: PersistAlias). In these cases, the error we get back will
	// contain the non-wrapped error message string we're looking for. We would
	// love to clean up all error wrapping to be consistent in Vault but we
	// considered that too high risk for now.
	if err != nil && strings.Contains(err.Error(), consts.ErrOverloaded.Error()) {
		logical.RespondWithStatusCode(resp, r, http.StatusServiceUnavailable)
		respondError(w, http.StatusServiceUnavailable, err)
		return resp, false, false
	}
	if errwrap.Contains(err, consts.ErrStandby.Error()) {
		respondStandby(core, w, rawReq)
		return resp, false, false
	}
	if err != nil && errwrap.Contains(err, logical.ErrPerfStandbyPleaseForward.Error()) {
		return nil, false, true
	}

	if resp != nil && len(resp.Headers) > 0 {
		// Set this here so it will take effect regardless of any other type of
		// response processing
		header := w.Header()
		for k, v := range resp.Headers {
			for _, h := range v {
				header.Add(k, h)
			}
		}

		switch {
		case resp.Secret != nil,
			resp.Auth != nil,
			len(resp.Data) > 0,
			resp.Redirect != "",
			len(resp.Warnings) > 0,
			resp.WrapInfo != nil:
			// Nothing, resp has data

		default:
			// We have an otherwise totally empty response except for headers,
			// so nil out the response now that the headers are written out
			resp = nil
		}
	}

	// If vault's core has already written to the response writer do not add any
	// additional output. Headers have already been sent. If the response writer
	// is set but has not been written to it likely means there was some kind of
	// error
	if r.ResponseWriter != nil && r.ResponseWriter.Written() {
		return nil, true, false
	}

	if respondErrorCommon(w, r, resp, err) {
		return resp, false, false
	}

	return resp, true, false
}

// respondStandby is used to trigger a redirect in the case that this Vault is currently a hot standby
func respondStandby(core *vault.Core, w http.ResponseWriter, r *http.Request) {
	reqURL := r.URL
	// Request the leader address
	_, redirectAddr, _, err := core.Leader()
	if err != nil {
		if err == vault.ErrHANotEnabled {
			// Standalone node, serve 503
			err = errors.New("node is not active")
			respondError(w, http.StatusServiceUnavailable, err)
			return
		}

		respondError(w, http.StatusInternalServerError, err)
		return
	}

	// If there is no leader, generate a 503 error
	if redirectAddr == "" {
		err = errors.New("no active Vault instance found")
		respondError(w, http.StatusServiceUnavailable, err)
		return
	}

	// Parse the redirect location
	redirectURL, err := url.Parse(redirectAddr)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}

	// Generate a redirect URL
	finalURL := url.URL{
		Scheme:   redirectURL.Scheme,
		Host:     redirectURL.Host,
		Path:     reqURL.Path,
		RawQuery: reqURL.RawQuery,
	}

	ctx := r.Context()
	ns, err := namespace.FromContext(ctx)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
	}
	// WebSockets schemas are ws or wss
	if websocketPaths.HasPath(trimPath(ns, reqURL.Path)) {
		if finalURL.Scheme == "http" {
			finalURL.Scheme = "ws"
		} else {
			finalURL.Scheme = "wss"
		}
	}

	originalPath, ok := logical.ContextOriginalRequestPathValue(ctx)
	if ok {
		finalURL.Path = originalPath
	}
	if ctx.Value(ocspEncodedSlashBypassKey{}) == true && reqURL.RawPath != "" {
		finalURL.RawPath = reqURL.RawPath
	}

	// Ensure there is a scheme, default to https
	if finalURL.Scheme == "" {
		finalURL.Scheme = "https"
	}

	// If we have an address, redirect! We use a 307 code
	// because we don't actually know if its permanent and
	// the request method should be preserved.
	w.Header().Set("Location", finalURL.String())
	w.WriteHeader(307)

	logical.IncrementResponseStatusCodeMetric(307)
}

// getTokenFromReq parse headers of the incoming request to extract token if
// present it accepts Authorization Bearer (RFC6750) and X-Vault-Token header.
// Returns true if the token was sourced from a Bearer header.
func getTokenFromReq(r *http.Request) (string, bool) {
	if token := r.Header.Get(consts.AuthHeaderName); token != "" {
		return token, false
	}
	if headers, ok := r.Header["Authorization"]; ok {
		// Reference for Authorization header format: https://tools.ietf.org/html/rfc7236#section-3

		// If string does not start by 'Bearer ', it is not one we would use,
		// but might be used by plugins
		for _, v := range headers {
			if !strings.HasPrefix(v, "Bearer ") {
				continue
			}
			return strings.TrimSpace(v[7:]), true
		}
	}
	return "", false
}

// requestAuth adds the token to the logical.Request if it exists.
func requestAuth(r *http.Request, req *logical.Request) {
	// Attach the header value if we have it
	token, fromAuthzHeader := getTokenFromReq(r)
	if token != "" {
		req.ClientToken = token
		req.ClientTokenSource = logical.ClientTokenFromVaultHeader
		if fromAuthzHeader {
			req.ClientTokenSource = logical.ClientTokenFromAuthzHeader
		}

	}
}

func requestPolicyOverride(r *http.Request, req *logical.Request) error {
	raw := r.Header.Get(PolicyOverrideHeaderName)
	if raw == "" {
		return nil
	}

	override, err := parseutil.ParseBool(raw)
	if err != nil {
		return err
	}

	req.PolicyOverride = override
	return nil
}

// requestWrapInfo adds the WrapInfo value to the logical.Request if wrap info exists
func requestWrapInfo(r *http.Request, req *logical.Request) (*logical.Request, error) {
	// First try for the header value
	wrapTTL := r.Header.Get(WrapTTLHeaderName)
	if wrapTTL == "" {
		return req, nil
	}

	// If it has an allowed suffix parse as a duration string
	dur, err := parseutil.ParseDurationSecond(wrapTTL)
	if err != nil {
		return req, err
	}
	if int64(dur) < 0 {
		return req, fmt.Errorf("requested wrap ttl cannot be negative")
	}

	req.WrapInfo = &logical.RequestWrapInfo{
		TTL: dur,
	}

	wrapFormat := r.Header.Get(WrapFormatHeaderName)
	switch wrapFormat {
	case "jwt":
		req.WrapInfo.Format = "jwt"
	}

	return req, nil
}

// parseMFAHeader parses the MFAHeaderName in the request headers and organizes
// them with MFA method name as the index.
func parseMFAHeader(req *logical.Request) error {
	if req == nil {
		return fmt.Errorf("request is nil")
	}

	if req.Headers == nil {
		return nil
	}

	// Reset and initialize the credentials in the request
	req.MFACreds = make(map[string][]string)

	for _, mfaHeaderValue := range req.Headers[canonicalMFAHeaderName] {
		// Skip the header with no value in it
		if mfaHeaderValue == "" {
			continue
		}

		// Handle the case where only method name is mentioned and no value
		// is supplied
		if !strings.Contains(mfaHeaderValue, ":") {
			// Mark the presence of method name, but set an empty set to it
			// indicating that there were no values supplied for the method
			if req.MFACreds[mfaHeaderValue] == nil {
				req.MFACreds[mfaHeaderValue] = []string{}
			}
			continue
		}

		shardSplits := strings.SplitN(mfaHeaderValue, ":", 2)
		if shardSplits[0] == "" {
			return fmt.Errorf("invalid data in header %q; missing method name or ID", MFAHeaderName)
		}

		if shardSplits[1] == "" {
			return fmt.Errorf("invalid data in header %q; missing method value", MFAHeaderName)
		}

		req.MFACreds[shardSplits[0]] = append(req.MFACreds[shardSplits[0]], shardSplits[1])
	}

	return nil
}

// isForm tries to determine whether the request should be
// processed as a form or as JSON.
//
// Virtually all existing use cases have assumed processing as JSON,
// and there has not been a Content-Type requirement in the API. In order to
// maintain backwards compatibility, this will err on the side of JSON.
// The request will be considered a form only if:
//
//  1. The content type is "application/x-www-form-urlencoded"
//  2. The start of the request doesn't look like JSON. For this test we
//     we expect the body to begin with { or [, ignoring leading whitespace.
func isForm(head []byte, contentType string) bool {
	contentType, _, err := mime.ParseMediaType(contentType)

	if err != nil || contentType != "application/x-www-form-urlencoded" {
		return false
	}

	// Look for the start of JSON or not-JSON, skipping any insignificant
	// whitespace (per https://tools.ietf.org/html/rfc7159#section-2).
	for _, c := range head {
		switch c {
		case ' ', '\t', '\n', '\r':
			continue
		case '[', '{': // JSON
			return false
		default: // not JSON
			return true
		}
	}

	return true
}

func respondError(w http.ResponseWriter, status int, err error) {
	logical.RespondError(w, status, err)
}

func respondErrorAndData(w http.ResponseWriter, status int, data interface{}, err error) {
	logical.RespondErrorAndData(w, status, data, err)
}

func respondErrorCommon(w http.ResponseWriter, req *logical.Request, resp *logical.Response, err error) bool {
	statusCode, newErr := logical.RespondErrorCommon(req, resp, err)
	if newErr == nil && statusCode == 0 {
		return false
	}

	// If ErrPermissionDenied occurs for OIDC protected resources (e.g., userinfo),
	// then respond with a JSON error format that complies with the specification.
	// This prevents the JSON error format from changing to a Vault-y format (i.e.,
	// the format that results from respondError) after an OIDC access token expires.
	if oidcPermissionDenied(req.Path, err) {
		respondOIDCPermissionDenied(w)
		return true
	}

	if resp != nil {
		if data := resp.Data["data"]; data != nil {
			respondErrorAndData(w, statusCode, data, newErr)
			return true
		}
		if body := resp.Data[logical.HTTPRawBodyError]; body != nil {
			if code := resp.Data[logical.HTTPStatusCode]; code != nil {
				if i, ok := code.(int); ok {
					// Defensively ignore non-int status codes
					statusCode = i
				}
			}
			switch v := body.(type) {
			case string:
				logical.RespondWithBody(w, statusCode, v)
			case []byte:
				logical.RespondWithBody(w, statusCode, string(v))
			default:
				respondError(w, http.StatusInternalServerError, fmt.Errorf("unable to decode body: %w", newErr))
			}
			return true
		}
	}
	respondError(w, statusCode, newErr)
	return true
}

func respondOk(w http.ResponseWriter, body interface{}) {
	w.Header().Set("Content-Type", "application/json")

	if body == nil {
		w.WriteHeader(http.StatusNoContent)
		defer logical.IncrementResponseStatusCodeMetric(http.StatusNoContent)
	} else {
		w.WriteHeader(http.StatusOK)
		defer logical.IncrementResponseStatusCodeMetric(http.StatusOK)
		enc := json.NewEncoder(w)
		enc.Encode(body)
	}
}

// oidcPermissionDenied returns true if the given path matches the
// UserInfo Endpoint published by Vault OIDC providers and the given
// error is a logical.ErrPermissionDenied.
func oidcPermissionDenied(path string, err error) bool {
	return errwrap.Contains(err, logical.ErrPermissionDenied.Error()) &&
		oidcProtectedPathRegex.MatchString(path)
}

// respondOIDCPermissionDenied writes a response to the given w for
// permission denied errors (expired token) on resources protected
// by OIDC access tokens. Currently, the UserInfo Endpoint is the only
// protected resource. See the following specifications for details:
//   - https://openid.net/specs/openid-connect-core-1_0.html#UserInfoError
//   - https://datatracker.ietf.org/doc/html/rfc6750#section-3.1
func respondOIDCPermissionDenied(w http.ResponseWriter) {
	errorCode := "invalid_token"
	errorDescription := logical.ErrPermissionDenied.Error()

	defer logical.IncrementResponseStatusCodeMetric(http.StatusUnauthorized)

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("WWW-Authenticate", fmt.Sprintf("Bearer error=%q,error_description=%q",
		errorCode, errorDescription))
	w.WriteHeader(http.StatusUnauthorized)

	var oidcResponse struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	oidcResponse.Error = errorCode
	oidcResponse.ErrorDescription = errorDescription

	enc := json.NewEncoder(w)
	enc.Encode(oidcResponse)
}

// trimPath removes the /v1/ prefix (if present) and the namespace from the path
func trimPath(ns *namespace.Namespace, path string) string {
	const v1Prefix = "/v1/"

	if strings.HasPrefix(path, v1Prefix) {
		return ns.TrimmedPath(path[len(v1Prefix):])
	}

	return ns.TrimmedPath(path)
}

// escapeAmbiguousLeadingChar percent-encodes the second byte of a redirect
// target if a browser could read the target as a network-path reference
// ("//host"): a backslash, or a tab, CR or LF, which browsers strip from URLs.
// The encoded form decodes to the same path. Other targets are unchanged.
func escapeAmbiguousLeadingChar(p string) string {
	if len(p) < 2 || p[0] != '/' {
		return p
	}
	switch p[1] {
	case '/', '\\', '\t', '\n', '\r':
		return fmt.Sprintf("/%%%02X%s", p[1], p[2:])
	}
	return p
}

// requiresSnapshot checks if the request requires a loaded snapshot, by
// checking for the existence of a snapshot query parameter
func requiresSnapshot(r *http.Request) bool {
	query := r.URL.Query()
	switch r.Method {
	case http.MethodGet, "LIST":
		return query.Has(VaultSnapshotReadParam)
	case http.MethodPut, http.MethodPost:
		return query.Has(VaultSnapshotRecoverParam) || r.Header.Get(VaultSnapshotRecoverParam) != ""
	}
	return false
}

func redirectPath(method, path string) bool {
	if alwaysRedirectPaths.HasPath(path) {
		return true
	}
	methodPaths, ok := perMethodAlwaysRedirectPaths[method]
	if !ok {
		return false
	}
	return methodPaths.HasPath(path)
}
