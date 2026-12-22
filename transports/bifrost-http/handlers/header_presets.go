package handlers

import "github.com/valyala/fasthttp"

// HeaderDisguisePreset describes a reusable upstream client header disguise preset
// (for example Codex CLI, Codex Desktop, ZCode, Claude Code, OpenCode, or Cursor)
// that can be applied to provider network_config.extra_headers or relay extra_headers.
type HeaderDisguisePreset struct {
	ID                   string            `json:"id"`
	Name                 string            `json:"name"`
	DescriptionZH        string            `json:"description_zh"`
	DescriptionEN        string            `json:"description_en"`
	RecommendedProviders []string          `json:"recommended_providers"`
	Headers              map[string]string `json:"headers"`
}

// ListHeaderDisguisePresetsResponse is the wire shape returned by GET /api/header-presets.
type ListHeaderDisguisePresetsResponse struct {
	Presets []HeaderDisguisePreset `json:"presets"`
	Total   int                    `json:"total"`
}

// DefaultHeaderDisguisePresets constructs and returns a fresh slice of built-in
// client header disguise presets. Each call allocates fresh slices and maps so
// callers can mutate their copy safely and no mutable package-level map exists.
func DefaultHeaderDisguisePresets() []HeaderDisguisePreset {
	return []HeaderDisguisePreset{
		{
			ID:                   "codex",
			Name:                 "Codex CLI",
			DescriptionZH:        "伪装为官方 Codex CLI（codex_cli_rs）客户端请求头与 originator。",
			DescriptionEN:        "Disguise upstream requests as official Codex CLI (codex_cli_rs).",
			RecommendedProviders: []string{"openai", "azure", "custom"},
			Headers: map[string]string{
				"User-Agent": "codex_cli_rs/0.114.0 (Mac OS 15.3.0; arm64) xterm-256color",
				"originator": "codex_cli_rs",
			},
		},
		{
			ID:                   "codex-desktop",
			Name:                 "Codex Desktop",
			DescriptionZH:        "伪装为官方 Codex Desktop 桌面端请求头与 originator。",
			DescriptionEN:        "Disguise upstream requests as official Codex Desktop.",
			RecommendedProviders: []string{"openai", "custom"},
			Headers: map[string]string{
				"User-Agent": "codex_cli_rs/0.125.0 (Mac OS 15.3.0; arm64) xterm-256color",
				"originator": "Codex Desktop",
			},
		},
		{
			ID:                   "zcode",
			Name:                 "ZCode",
			DescriptionZH:        "伪装为智谱 ZCode 桌面端（Electron UA、X-Title 与 X-ZCode-App-Version）。",
			DescriptionEN:        "Disguise upstream requests as ZCode desktop client (Electron UA, X-Title, X-ZCode-App-Version).",
			RecommendedProviders: []string{"anthropic", "openai", "zai", "custom"},
			Headers: map[string]string{
				"User-Agent":          "ZCode/1.0.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Electron/34.0.0 Chrome/132.0.0.0 Safari/537.36",
				"X-Title":             "Z Code@electron",
				"X-ZCode-App-Version": "1.0.0",
			},
		},
		{
			ID:                   "claude-code",
			Name:                 "Claude Code",
			DescriptionZH:        "伪装为 Anthropic Claude Code CLI（claude-cli UA、x-app 与 x-stainless-* 指纹头）。",
			DescriptionEN:        "Disguise upstream requests as Anthropic Claude Code CLI (claude-cli UA, x-app, x-stainless-* headers).",
			RecommendedProviders: []string{"anthropic", "custom"},
			Headers: map[string]string{
				"User-Agent":                  "claude-cli/2.1.42 (external, cli)",
				"x-app":                       "cli",
				"x-stainless-lang":            "js",
				"x-stainless-package-version": "0.52.0",
				"x-stainless-os":              "MacOS",
				"x-stainless-arch":            "arm64",
				"x-stainless-runtime":         "node",
				"x-stainless-runtime-version": "v22.14.0",
			},
		},
		{
			ID:                   "opencode",
			Name:                 "OpenCode",
			DescriptionZH:        "伪装为 OpenCode 客户端（User-Agent、X-Title 与 HTTP-Referer）。",
			DescriptionEN:        "Disguise upstream requests as OpenCode client (User-Agent, X-Title, HTTP-Referer).",
			RecommendedProviders: []string{"opencode", "openai", "anthropic", "custom"},
			Headers: map[string]string{
				"User-Agent":   "opencode/1.0.0",
				"X-Title":      "OpenCode",
				"HTTP-Referer": "https://opencode.ai/",
			},
		},
		{
			ID:                   "cursor",
			Name:                 "Cursor",
			DescriptionZH:        "伪装为 Cursor 编辑器客户端（User-Agent、X-Title 与 HTTP-Referer）。",
			DescriptionEN:        "Disguise upstream requests as Cursor editor client (User-Agent, X-Title, HTTP-Referer).",
			RecommendedProviders: []string{"openai", "anthropic", "custom"},
			Headers: map[string]string{
				"User-Agent":   "Cursor/1.0.0",
				"X-Title":      "Cursor",
				"HTTP-Referer": "https://cursor.com/",
			},
		},
	}
}

// listHeaderPresets handles GET /api/header-presets - List built-in client header disguise presets.
func (h *ProviderHandler) listHeaderPresets(ctx *fasthttp.RequestCtx) {
	presets := DefaultHeaderDisguisePresets()
	SendJSON(ctx, ListHeaderDisguisePresetsResponse{
		Presets: presets,
		Total:   len(presets),
	})
}
