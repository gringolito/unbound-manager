// Package httpapi serves the API that api/openapi.yaml describes.
package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"net/http"

	"github.com/gringolito/unbound-manager/conf"
	"github.com/gringolito/unbound-manager/unbound"
)

const basePath = "/api/v1"

// Settings is the part of unbound.Manager that the handlers call.
type Settings interface {
	AccessControlRules() ([]conf.AccessControlRule, error)
	FindAccessControlRule(network conf.Network) (conf.AccessControlRule, error)
	CreateAccessControlRule(ctx context.Context, rule conf.AccessControlRule) error
	UpdateAccessControlRule(ctx context.Context, rule conf.AccessControlRule) error
	DeleteAccessControlRule(ctx context.Context, network conf.Network) error

	StubZones() ([]conf.StubZone, error)
	FindStubZone(name conf.Name) (conf.StubZone, error)
	CreateStubZone(ctx context.Context, zone conf.StubZone) error
	UpdateStubZone(ctx context.Context, zone conf.StubZone) error
	DeleteStubZone(ctx context.Context, name conf.Name) error
}

type response struct {
	status   int
	location string
	body     any
	// entry names what the request is about, for the log. Failures set it too.
	entry string
}

type handler struct {
	settings Settings
	verifier *Verifier
	log      *slog.Logger
}

// New returns the API's handler. A nil log means slog.Default().
func New(settings Settings, verifier *Verifier, log *slog.Logger) http.Handler {
	if log == nil {
		log = slog.Default()
	}

	h := &handler{settings: settings, verifier: verifier, log: log}
	mux := http.NewServeMux()

	route := func(pattern, operation, scope string, serve func(http.ResponseWriter, *http.Request) (response, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			h.serve(w, r, operation, scope, serve)
		})
	}

	const collection, item = basePath + "/stub-zones", basePath + "/stub-zones/{zoneName}"

	route("GET "+collection, "listStubZones", scopeRead, h.listStubZones)
	route("POST "+collection, "createStubZone", scopeWrite, h.createStubZone)
	route("GET "+item, "readStubZone", scopeRead, h.readStubZone)
	route("PUT "+item, "updateStubZone", scopeWrite, h.updateStubZone)
	route("DELETE "+item, "deleteStubZone", scopeWrite, h.deleteStubZone)

	const rule = accessControlPath + "/{address}/{prefixLength}"

	route("GET "+accessControlPath, "listAccessControlRules", scopeRead, h.listAccessControlRules)
	route("POST "+accessControlPath, "createAccessControlRule", scopeWrite, h.createAccessControlRule)
	route("GET "+rule, "readAccessControlRule", scopeRead, h.readAccessControlRule)
	route("PUT "+rule, "updateAccessControlRule", scopeWrite, h.updateAccessControlRule)
	route("DELETE "+rule, "deleteAccessControlRule", scopeWrite, h.deleteAccessControlRule)

	return mux
}

func (h *handler) serve(
	w http.ResponseWriter, r *http.Request, operation, scope string,
	serve func(http.ResponseWriter, *http.Request) (response, error),
) {
	ctx := r.Context()
	requestID := rand.Text()
	log := h.log.With("request_id", requestID, "operation", operation)

	token, err := h.verifier.verify(r.Header.Get("Authorization"))
	if err != nil {
		w.Header().Set("WWW-Authenticate", "Bearer")
		h.fail(ctx, w, log, requestID, problem{
			Status: http.StatusUnauthorized,
			Code:   "unauthenticated",
			Detail: "The bearer token is missing or isn't valid.",
		}, err)

		return
	}

	log = log.With("subject", token.Subject)

	if !token.allows(scope) {
		h.fail(ctx, w, log, requestID, problem{
			Status: http.StatusForbidden,
			Code:   "missing_scope",
			Detail: "The token lacks the scope " + scope + ".",
			Scope:  scope,
		}, nil)

		return
	}

	res, err := serve(w, r)
	if res.entry != "" {
		log = log.With("entry", res.entry)
	}

	if err != nil {
		h.fail(ctx, w, log, requestID, problemFor(err), err)

		return
	}

	if scope == scopeWrite {
		log.InfoContext(ctx, "change applied", "status", res.status)
	} else {
		log.DebugContext(ctx, "request served", "status", res.status)
	}

	if res.location != "" {
		w.Header().Set("Location", res.location)
	}

	if res.body == nil {
		w.WriteHeader(res.status)

		return
	}

	write(ctx, w, log, res.status, "application/json", res.body)
}

func (h *handler) fail(
	ctx context.Context, w http.ResponseWriter, log *slog.Logger, requestID string, p problem, cause error,
) {
	p.RequestID = requestID
	p.Title = http.StatusText(p.Status)

	attrs := []any{"status", p.Status, "detail", p.Detail}

	if rejected, ok := errors.AsType[*unbound.RejectedError](cause); ok {
		attrs = append(attrs, "unbound_output", rejected.Output, "error", cause)
	}

	if p.Status >= http.StatusInternalServerError {
		log.ErrorContext(ctx, "request failed", append(attrs, "error", cause)...)
	} else {
		if p.Status == http.StatusUnauthorized || p.Code == "conflicting_change" {
			attrs = append(attrs, "reason", cause)
		}

		log.WarnContext(ctx, "request failed", attrs...)
	}

	write(ctx, w, log, p.Status, "application/problem+json", p)
}

func write(ctx context.Context, w http.ResponseWriter, log *slog.Logger, status int, contentType string, body any) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)

	if err := json.MarshalWrite(w, body); err != nil {
		log.DebugContext(ctx, "couldn't send the response", "error", err)
	}
}
