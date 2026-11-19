// Package codexfingerprint normalizes the client identity the ChatGPT Codex
// upstream sees. Codex CLI sends its own version in the handshake and in every
// request, and the upstream attributes quotas and load-shedding decisions to
// that identity. Operators running one gateway for several people therefore see
// each installed CLI version as a different client.
//
// The plugin rewrites only the identity headers — User-Agent, originator,
// version and the WebSocket beta flag — on traffic bound for chatgpt.com:
//
//   - PreLLMHook sets BifrostContextKeyExtraHeaders for the HTTP passthrough
//     route, which the provider applies after the client's own headers.
//   - CodexHandshakeHeaders feeds the Responses WebSocket relay, which applies
//     them after the caller's own handshake headers.
//
// It does not touch credentials, OAuth sign-in, session identifiers, TLS, or any
// provider other than the Codex lane; the caller's own ChatGPT token is still
// what authenticates upstream, so requests remain the caller's.
package codexfingerprint

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"
)

const (
	// PluginName is the canonical name registered for the plugin.
	PluginName = "codex-fingerprint"

	// DefaultUserAgent is the identity the current official Codex CLI sends. The
	// version moves with the upstream's own A/B observation: requests carrying an
	// older originator were load-shed while codex_cli_rs succeeded from the same
	// account, so User-Agent and originator are configured together.
	DefaultUserAgent = "codex_cli_rs/0.149.1 (Mac OS 26.3.1; arm64) iTerm.app/3.6.9"
	// DefaultOriginator is the originator header the official CLI sends.
	DefaultOriginator = "codex_cli_rs"
	// DefaultWebsocketBeta is the beta flag the official CLI advertises for the
	// Codex Responses WebSocket.
	DefaultWebsocketBeta = "responses_websockets=2026-02-06"

	// chatGPTUpstreamHost is the only host this plugin rewrites. The Codex lane
	// reaches it directly, so the host alone identifies the traffic.
	chatGPTUpstreamHost = "chatgpt.com"

	headerUserAgent  = "User-Agent"
	headerOriginator = "originator"
	headerVersion    = "version"
	headerOpenAIBeta = "openai-beta"
)

// Config is the plugin configuration. Every field is optional: an empty value
// falls back to the official Codex CLI identity above, and an empty
// websocket_beta leaves the client's own beta flag in place.
type Config struct {
	UserAgent     string `json:"user_agent"`
	Originator    string `json:"originator"`
	Version       string `json:"version"`
	WebsocketBeta string `json:"websocket_beta"`
	// Headers adds or overrides any other identity header on the same two paths,
	// for fields the four named options do not cover (session_id, conversation_id,
	// ChatGPT-Account-ID, x-codex-* and so on). Names in reservedHeaders are
	// refused: the relay owns the handshake and the caller's credentials, so a
	// config cannot take them over.
	Headers map[string]string `json:"headers"`
}

// Plugin implements schemas.LLMPlugin and schemas.CodexHandshakeFingerprint.
type Plugin struct {
	logger schemas.Logger
	config Config
}

// Init builds the plugin, applying the official-identity defaults and refusing a
// value that could inject a header (a CR, LF or other control character).
func Init(config *Config, logger schemas.Logger) (*Plugin, error) {
	// A nil logger is tolerated: the plugin never logs, and a caller that builds it in a
	// test or an embedded runtime has no logger to hand.
	resolved := Config{
		UserAgent:     DefaultUserAgent,
		Originator:    DefaultOriginator,
		WebsocketBeta: DefaultWebsocketBeta,
	}
	if config != nil && len(config.Headers) > 0 {
		extra, err := normalizeExtraHeaders(config.Headers)
		if err != nil {
			return nil, err
		}
		resolved.Headers = extra
	}
	if config != nil {
		// Refuse a control character before trimming: a value that only becomes safe
		// once trimmed was still a typo the operator needs to see.
		for name, value := range map[string]string{
			headerUserAgent:  config.UserAgent,
			headerOriginator: config.Originator,
			headerVersion:    config.Version,
			headerOpenAIBeta: config.WebsocketBeta,
		} {
			if strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
				return nil, fmt.Errorf("%s contains a control character", name)
			}
		}
		if value := strings.TrimSpace(config.UserAgent); value != "" {
			resolved.UserAgent = value
		}
		if value := strings.TrimSpace(config.Originator); value != "" {
			resolved.Originator = value
		}
		resolved.Version = strings.TrimSpace(config.Version)
		if value := strings.TrimSpace(config.WebsocketBeta); value != "" {
			resolved.WebsocketBeta = value
		}
	}
	return &Plugin{logger: logger, config: resolved}, nil
}

// GetName returns the registered plugin name.
func (p *Plugin) GetName() string { return PluginName }

// GetPluginMetadata describes the plugin for the panel.
func (p *Plugin) GetPluginMetadata() schemas.PluginMetadata {
	return schemas.PluginMetadata{
		Description:   "Normalizes the Codex client identity on ChatGPT Codex upstream traffic, including any extra identity header the operator configures.",
		DescriptionZh: "在 ChatGPT Codex 上游流量上统一 Codex 客户端标识，并可追加任意身份头配置。",
		Features: []string{
			"Rewrites the Responses WebSocket handshake identity",
			"Rewrites the HTTP passthrough identity headers",
			"Adds or overrides any other identity header via `headers`",
			"Leaves credentials, tokens, TLS and every other provider untouched",
		},
	}
}

// Cleanup releases nothing: the plugin holds only its configuration.
func (p *Plugin) Cleanup() error { return nil }

// PreRequestHook takes no routing decision.
func (p *Plugin) PreRequestHook(_ *schemas.BifrostContext, _ *schemas.BifrostRequest) error {
	return nil
}

// PreLLMHook applies the identity headers to a Codex HTTP passthrough turn.
// Requests for any other host are returned untouched, without allocating.
func (p *Plugin) PreLLMHook(ctx *schemas.BifrostContext, req *schemas.BifrostRequest) (*schemas.BifrostRequest, *schemas.LLMPluginShortCircuit, error) {
	if !isCodexPassthrough(req) || ctx == nil {
		return req, nil, nil
	}
	headers, _ := ctx.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
	merged := make(map[string][]string, len(headers)+4)
	for name, values := range headers {
		merged[name] = values
	}
	for name, value := range p.headers() {
		merged[name] = []string{value}
	}
	ctx.SetValue(schemas.BifrostContextKeyExtraHeaders, merged)
	return req, nil, nil
}

// PostLLMHook leaves the response untouched.
func (p *Plugin) PostLLMHook(_ *schemas.BifrostContext, resp *schemas.BifrostResponse, bifrostErr *schemas.BifrostError) (*schemas.BifrostResponse, *schemas.BifrostError, error) {
	return resp, bifrostErr, nil
}

// CodexHandshakeHeaders returns the identity the Codex WebSocket handshake sends
// upstream. The relay applies these after the caller's own headers.
func (p *Plugin) CodexHandshakeHeaders(_ *schemas.BifrostContext) map[string]string {
	return p.headers()
}

// headers is the identity set shared by the handshake and the HTTP route. An
// unset version or beta flag is omitted so the caller's own value survives.
func (p *Plugin) headers() map[string]string {
	headers := map[string]string{
		headerUserAgent:  p.config.UserAgent,
		headerOriginator: p.config.Originator,
	}
	if p.config.Version != "" {
		headers[headerVersion] = p.config.Version
	}
	if p.config.WebsocketBeta != "" {
		headers[headerOpenAIBeta] = p.config.WebsocketBeta
	}
	// Configured extras win over the named options, so an operator can override the
	// user_agent shortcut from one place without editing both.
	for name, value := range p.config.Headers {
		headers[name] = value
	}
	return headers
}

// reservedHeaders are the handshake and credential headers a config may not set: the relay
// owns the upgrade, and the caller's own token, cookies and host must keep authenticating.
var reservedHeaders = map[string]struct{}{
	"upgrade": {}, "connection": {}, "host": {}, "content-length": {}, "content-type": {},
	"transfer-encoding": {}, "te": {}, "trailer": {}, "keep-alive": {}, "cookie": {},
	"authorization": {}, "proxy-authorization": {}, "proxy-authenticate": {}, "origin": {},
	"sec-websocket-key": {}, "sec-websocket-version": {}, "sec-websocket-extensions": {},
	"sec-websocket-protocol": {}, "sec-websocket-accept": {},
}

// normalizeExtraHeaders trims and validates the operator's extra identity headers. A reserved
// name, an empty name/value or a control character fails the load rather than being dropped:
// a config that cannot apply is a mistake the operator needs to see.
func normalizeExtraHeaders(raw map[string]string) (map[string]string, error) {
	normalized := make(map[string]string, len(raw))
	for name, value := range raw {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, fmt.Errorf("headers contains an empty header name")
		}
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "sec-websocket-") {
			return nil, fmt.Errorf("headers may not set %q: the relay owns the handshake", name)
		}
		if _, reserved := reservedHeaders[lower]; reserved {
			return nil, fmt.Errorf("headers may not set %q: the relay owns it", name)
		}
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, fmt.Errorf("headers[%s] is empty", name)
		}
		if strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f || r == ':' }) {
			return nil, fmt.Errorf("headers contains an invalid header name")
		}
		if strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return nil, fmt.Errorf("headers[%s] contains a control character", name)
		}
		normalized[name] = value
	}
	return normalized, nil
}

// isCodexPassthrough reports whether req is a passthrough turn bound for the
// Codex upstream at chatgpt.com. Every other request stays untouched.
func isCodexPassthrough(req *schemas.BifrostRequest) bool {
	if req == nil || req.PassthroughRequest == nil {
		return false
	}
	switch req.RequestType {
	case schemas.PassthroughRequest, schemas.PassthroughStreamRequest:
	default:
		return false
	}
	upstream, err := url.Parse(req.PassthroughRequest.UpstreamURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(upstream.Hostname())
	return host == chatGPTUpstreamHost || strings.HasSuffix(host, "."+chatGPTUpstreamHost)
}
