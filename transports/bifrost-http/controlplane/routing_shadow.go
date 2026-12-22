package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"time"

	"github.com/fasthttp/router"
	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/valyala/fasthttp"
	"gorm.io/gorm"
)

const (
	defaultRoutingShadowQueueSize = 128
	maxRoutingShadowQueueSize     = 4096
	maxRoutingShadowRequestBytes  = 8 * 1024
)

var (
	// ErrRoutingShadowRequest indicates invalid shadow evaluation parameters or uncompilable policy version.
	ErrRoutingShadowRequest = errors.New("invalid routing shadow configuration")
	// ErrRoutingShadowUnavailable indicates routing shadow evaluation cannot be attached in this runtime.
	ErrRoutingShadowUnavailable = errors.New("routing shadow evaluation is unavailable")
)

// RoutingShadowConfig configures runtime candidate-policy shadow evaluation against live traffic.
type RoutingShadowConfig struct {
	VersionID  string  `json:"version_id"`
	SampleRate float64 `json:"sample_rate"`
	QueueSize  int     `json:"queue_size"`
}

// RoutingShadowDecisionSnapshot captures the non-secret routing verdict for comparison in control-plane UI.
type RoutingShadowDecisionSnapshot struct {
	MatchedRuleID   string   `json:"matched_rule_id,omitempty"`
	MatchedRuleName string   `json:"matched_rule_name,omitempty"`
	Provider        string   `json:"provider,omitempty"`
	Model           string   `json:"model,omitempty"`
	KeyID           string   `json:"key_id,omitempty"`
	Fallbacks       []string `json:"fallbacks,omitempty"`
	TTFTTimeoutMs   int64    `json:"ttft_timeout_ms,omitempty"`
}

// RoutingShadowReportItem represents one sampled live-vs-candidate shadow evaluation outcome.
type RoutingShadowReportItem struct {
	Timestamp    time.Time                      `json:"timestamp"`
	RequestType  string                         `json:"request_type"`
	Provider     string                         `json:"provider"`
	Model        string                         `json:"model"`
	VirtualKeyID string                         `json:"virtual_key_id,omitempty"`
	Match        bool                           `json:"match"`
	CandidateErr string                         `json:"candidate_error,omitempty"`
	Live         *RoutingShadowDecisionSnapshot `json:"live,omitempty"`
	Candidate    *RoutingShadowDecisionSnapshot `json:"candidate,omitempty"`
}

// RoutingShadowStatus summarizes the active shadow evaluator configuration and bounded report ring buffer.
type RoutingShadowStatus struct {
	Active        bool                      `json:"active"`
	VersionID     string                    `json:"version_id,omitempty"`
	VersionName   string                    `json:"version_name,omitempty"`
	SampleRate    float64                   `json:"sample_rate"`
	QueueSize     int                       `json:"queue_size"`
	TotalReports  int64                     `json:"total_reports"`
	MatchCount    int64                     `json:"match_count"`
	MismatchCount int64                     `json:"mismatch_count"`
	ErrorCount    int64                     `json:"error_count"`
	Reports       []RoutingShadowReportItem `json:"reports"`
}

// RoutingShadowController manages the process-local asynchronous shadow evaluator.
type RoutingShadowController interface {
	GetRoutingShadowStatus(ctx context.Context) (RoutingShadowStatus, error)
	ConfigureRoutingShadow(ctx context.Context, store *Store, req RoutingShadowConfig, actor string) (RoutingShadowStatus, error)
	ClearRoutingShadow(ctx context.Context, store *Store, actor string) (RoutingShadowStatus, error)
}

func normalizeRoutingShadowConfig(cfg RoutingShadowConfig) (RoutingShadowConfig, error) {
	if uuid.Validate(cfg.VersionID) != nil || len(cfg.VersionID) != 36 {
		return RoutingShadowConfig{}, errors.New("version_id must be a valid policy version UUID")
	}
	if math.IsNaN(cfg.SampleRate) || math.IsInf(cfg.SampleRate, 0) || cfg.SampleRate <= 0 || cfg.SampleRate > 1 {
		return RoutingShadowConfig{}, errors.New("sample_rate must be finite in (0, 1]")
	}
	if cfg.QueueSize < 0 || cfg.QueueSize > maxRoutingShadowQueueSize {
		return RoutingShadowConfig{}, errors.New("queue_size must be between 0 and 4096")
	}
	if cfg.QueueSize == 0 {
		cfg.QueueSize = defaultRoutingShadowQueueSize
	}
	return cfg, nil
}

// RegisterRoutingShadowRoutes mounts admin control-plane endpoints for runtime shadow policy evaluation.
func (h *Handler) RegisterRoutingShadowRoutes(r *router.Router, middlewares ...schemas.BifrostHTTPMiddleware) {
	guarded := append(append([]schemas.BifrostHTTPMiddleware{}, middlewares...), h.AdminAccessMiddleware())
	wrap := func(fn fasthttp.RequestHandler) fasthttp.RequestHandler {
		next := lib.ChainMiddlewares(fn, guarded...)
		return func(ctx *fasthttp.RequestCtx) {
			ctx.Response.Header.Set("Cache-Control", "no-store")
			next(ctx)
		}
	}
	r.GET("/api/control-plane/routing/shadow", wrap(h.getRoutingShadow))
	r.PUT("/api/control-plane/routing/shadow", wrap(h.configureRoutingShadow))
	r.DELETE("/api/control-plane/routing/shadow", wrap(h.clearRoutingShadow))
}

func (h *Handler) getRoutingShadow(ctx *fasthttp.RequestCtx) {
	if h.shadow == nil {
		writeJSON(ctx, fasthttp.StatusOK, RoutingShadowStatus{
			Reports: []RoutingShadowReportItem{},
		})
		return
	}
	opCtx, cancel := controlPlaneContext()
	defer cancel()
	status, err := h.shadow.GetRoutingShadowStatus(opCtx)
	if err != nil {
		sendRoutingShadowError(ctx, err)
		return
	}
	if status.Reports == nil {
		status.Reports = []RoutingShadowReportItem{}
	}
	writeJSON(ctx, fasthttp.StatusOK, status)
}

func (h *Handler) configureRoutingShadow(ctx *fasthttp.RequestCtx) {
	if h.shadow == nil {
		writeError(ctx, fasthttp.StatusServiceUnavailable, ErrRoutingShadowUnavailable)
		return
	}
	var raw RoutingShadowConfig
	if !decodeRoutingShadowJSON(ctx, &raw) {
		return
	}
	cfg, err := normalizeRoutingShadowConfig(raw)
	if err != nil {
		writeError(ctx, fasthttp.StatusBadRequest, err)
		return
	}
	opCtx, cancel := controlPlaneAuditContext(ctx)
	defer cancel()
	status, err := h.shadow.ConfigureRoutingShadow(opCtx, h.store, cfg, auditActor(ctx))
	if err != nil {
		sendRoutingShadowError(ctx, err)
		return
	}
	if status.Reports == nil {
		status.Reports = []RoutingShadowReportItem{}
	}
	writeJSON(ctx, fasthttp.StatusOK, status)
}

func (h *Handler) clearRoutingShadow(ctx *fasthttp.RequestCtx) {
	if h.shadow == nil {
		writeError(ctx, fasthttp.StatusServiceUnavailable, ErrRoutingShadowUnavailable)
		return
	}
	opCtx, cancel := controlPlaneAuditContext(ctx)
	defer cancel()
	status, err := h.shadow.ClearRoutingShadow(opCtx, h.store, auditActor(ctx))
	if err != nil {
		sendRoutingShadowError(ctx, err)
		return
	}
	if status.Reports == nil {
		status.Reports = []RoutingShadowReportItem{}
	}
	writeJSON(ctx, fasthttp.StatusOK, status)
}

func decodeRoutingShadowJSON(ctx *fasthttp.RequestCtx, target any) bool {
	if len(ctx.PostBody()) == 0 || len(ctx.PostBody()) > maxRoutingShadowRequestBytes {
		writeError(ctx, fasthttp.StatusBadRequest, errors.New("invalid routing shadow configuration JSON"))
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(ctx.PostBody()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeError(ctx, fasthttp.StatusBadRequest, errors.New("invalid routing shadow configuration JSON"))
		return false
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		writeError(ctx, fasthttp.StatusBadRequest, errors.New("invalid routing shadow configuration JSON"))
		return false
	}
	return true
}

func sendRoutingShadowError(ctx *fasthttp.RequestCtx, err error) {
	switch {
	case errors.Is(err, ErrRoutingShadowRequest):
		writeError(ctx, fasthttp.StatusBadRequest, err)
	case errors.Is(err, gorm.ErrRecordNotFound):
		writeError(ctx, fasthttp.StatusNotFound, errors.New("routing policy version does not exist"))
	case errors.Is(err, ErrRoutingShadowUnavailable):
		writeError(ctx, fasthttp.StatusServiceUnavailable, err)
	default:
		writeError(ctx, fasthttp.StatusInternalServerError, errors.New("routing shadow operation failed"))
	}
}
