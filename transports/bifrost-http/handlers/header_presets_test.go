package handlers

import (
	"context"
	"encoding/json"
	"testing"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib/libtest"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
)

func TestHeaderDisguisePresets_EndpointAndDefaults(t *testing.T) {
	SetLogger(&mockLogger{})
	lib.SetLogger(&mockLogger{})

	h := &ProviderHandler{}
	ctx := newBareRequestCtx()
	ctx.Request.Header.SetMethod(fasthttp.MethodGet)
	ctx.Request.SetRequestURI("/api/header-presets")

	h.listHeaderPresets(ctx)

	require.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode(), string(ctx.Response.Body()))

	var resp ListHeaderDisguisePresetsResponse
	require.NoError(t, json.Unmarshal(ctx.Response.Body(), &resp))
	require.Equal(t, len(resp.Presets), resp.Total)
	require.GreaterOrEqual(t, resp.Total, 6)

	byID := make(map[string]HeaderDisguisePreset, len(resp.Presets))
	for _, preset := range resp.Presets {
		require.NotEmpty(t, preset.ID)
		require.NotEmpty(t, preset.Name)
		require.NotEmpty(t, preset.DescriptionZH)
		require.NotEmpty(t, preset.DescriptionEN)
		require.NotEmpty(t, preset.Headers["User-Agent"], "preset %s must define User-Agent", preset.ID)
		_, dup := byID[preset.ID]
		require.False(t, dup, "duplicate preset ID %q", preset.ID)
		byID[preset.ID] = preset
	}

	for _, requiredID := range []string{"codex", "codex-desktop", "zcode", "claude-code", "opencode", "cursor"} {
		require.Contains(t, byID, requiredID)
	}
	require.Equal(t, "codex_cli_rs", byID["codex"].Headers["originator"])
	require.Equal(t, "Codex Desktop", byID["codex-desktop"].Headers["originator"])
	require.Equal(t, "Z Code@electron", byID["zcode"].Headers["X-Title"])
	require.Equal(t, "1.0.0", byID["zcode"].Headers["X-ZCode-App-Version"])
	require.Equal(t, "cli", byID["claude-code"].Headers["x-app"])
}

func TestHeaderDisguisePresets_ReturnsFreshCopies(t *testing.T) {
	first := DefaultHeaderDisguisePresets()
	first[0].Headers["User-Agent"] = "mutated"
	first[0].RecommendedProviders[0] = "mutated"

	second := DefaultHeaderDisguisePresets()
	require.NotEqual(t, "mutated", second[0].Headers["User-Agent"])
	require.NotEqual(t, "mutated", second[0].RecommendedProviders[0])
}

func TestProviderExtraHeaders_PresetRoundTripAndSwitch(t *testing.T) {
	SetLogger(&mockLogger{})
	lib.SetLogger(&mockLogger{})
	bg := context.Background()

	cfg := libtest.Config(t, map[schemas.ModelProvider]configstore.ProviderConfig{
		schemas.OpenAI: {
			NetworkConfig: &schemas.NetworkConfig{
				BaseURL: "https://api.example.com",
			},
		},
	}, map[schemas.ModelProvider][]schemas.Key{
		schemas.OpenAI: {{ID: "k1", Name: "first", Value: *schemas.NewSecretVar("sk-1"), Models: schemas.WhiteList{"*"}, Weight: 1}},
	})
	client, err := bifrost.Init(bg, schemas.BifrostConfig{
		Account: lib.NewBaseAccount(cfg),
		Logger:  bifrost.NewDefaultLogger(schemas.LogLevelError),
	})
	require.NoError(t, err)
	t.Cleanup(client.Shutdown)
	cfg.SetBifrostClient(client)
	h, err := NewProviderHandler(&mockProviderManager{}, cfg, client)
	require.NoError(t, err)

	// 1. Apply Codex CLI preset alongside a custom X-Tenant header.
	codexBody := `{
		"network_config": {
			"base_url": "https://api.example.com",
			"extra_headers": {
				"X-Tenant": "acme",
				"User-Agent": "codex_cli_rs/0.114.0 (Mac OS 15.3.0; arm64) xterm-256color",
				"originator": "codex_cli_rs"
			}
		},
		"concurrency_and_buffer_size": {"concurrency": 4, "buffer_size": 16}
	}`
	putCtx := newBareRequestCtx()
	putCtx.Request.Header.SetMethod(fasthttp.MethodPut)
	putCtx.Request.SetBody([]byte(codexBody))
	putCtx.SetUserValue("provider", string(schemas.OpenAI))
	h.updateProvider(putCtx)
	require.Equal(t, fasthttp.StatusOK, putCtx.Response.StatusCode(), string(putCtx.Response.Body()))

	// 2. GET returns redacted header values (<REDACTED>) while keeping keys visible.
	getCtx := newBareRequestCtx()
	getCtx.Request.Header.SetMethod(fasthttp.MethodGet)
	getCtx.SetUserValue("provider", string(schemas.OpenAI))
	h.getProvider(getCtx)
	require.Equal(t, fasthttp.StatusOK, getCtx.Response.StatusCode(), string(getCtx.Response.Body()))

	var getResp struct {
		NetworkConfig struct {
			ExtraHeaders map[string]string `json:"extra_headers"`
		} `json:"network_config"`
	}
	require.NoError(t, json.Unmarshal(getCtx.Response.Body(), &getResp))
	require.Equal(t, "<REDACTED>", getResp.NetworkConfig.ExtraHeaders["User-Agent"])
	require.Equal(t, "<REDACTED>", getResp.NetworkConfig.ExtraHeaders["originator"])
	require.Equal(t, "<REDACTED>", getResp.NetworkConfig.ExtraHeaders["X-Tenant"])

	// 3. Re-saving with echoed <REDACTED> values preserves stored secrets.
	echoCtx := newBareRequestCtx()
	echoCtx.Request.Header.SetMethod(fasthttp.MethodPut)
	echoCtx.Request.SetBody([]byte(`{
		"network_config": {
			"base_url": "https://api.example.com",
			"extra_headers": {
				"X-Tenant": "<REDACTED>",
				"User-Agent": "<REDACTED>",
				"originator": "<REDACTED>"
			}
		},
		"concurrency_and_buffer_size": {"concurrency": 4, "buffer_size": 16}
	}`))
	echoCtx.SetUserValue("provider", string(schemas.OpenAI))
	h.updateProvider(echoCtx)
	require.Equal(t, fasthttp.StatusOK, echoCtx.Response.StatusCode(), string(echoCtx.Response.Body()))

	stored, err := cfg.ConfigStore.GetProviderConfig(bg, schemas.OpenAI)
	require.NoError(t, err)
	tenantVal := stored.NetworkConfig.ExtraHeaders["X-Tenant"]
	originatorVal := stored.NetworkConfig.ExtraHeaders["originator"]
	require.Equal(t, "acme", tenantVal.GetValue())
	require.Equal(t, "codex_cli_rs", originatorVal.GetValue())

	// 4. Switching to ZCode preset replaces disguise headers while preserving redacted X-Tenant.
	zcodeCtx := newBareRequestCtx()
	zcodeCtx.Request.Header.SetMethod(fasthttp.MethodPut)
	zcodeCtx.Request.SetBody([]byte(`{
		"network_config": {
			"base_url": "https://api.example.com",
			"extra_headers": {
				"X-Tenant": "<REDACTED>",
				"User-Agent": "ZCode/1.0.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Electron/34.0.0 Chrome/132.0.0.0 Safari/537.36",
				"X-Title": "Z Code@electron",
				"X-ZCode-App-Version": "1.0.0"
			}
		},
		"concurrency_and_buffer_size": {"concurrency": 4, "buffer_size": 16}
	}`))
	zcodeCtx.SetUserValue("provider", string(schemas.OpenAI))
	h.updateProvider(zcodeCtx)
	require.Equal(t, fasthttp.StatusOK, zcodeCtx.Response.StatusCode(), string(zcodeCtx.Response.Body()))

	storedAfterSwitch, err := cfg.ConfigStore.GetProviderConfig(bg, schemas.OpenAI)
	require.NoError(t, err)
	switchedTenant := storedAfterSwitch.NetworkConfig.ExtraHeaders["X-Tenant"]
	switchedTitle := storedAfterSwitch.NetworkConfig.ExtraHeaders["X-Title"]
	switchedVersion := storedAfterSwitch.NetworkConfig.ExtraHeaders["X-ZCode-App-Version"]
	require.Equal(t, "acme", switchedTenant.GetValue())
	require.Equal(t, "Z Code@electron", switchedTitle.GetValue())
	require.Equal(t, "1.0.0", switchedVersion.GetValue())
	_, hasOriginator := storedAfterSwitch.NetworkConfig.ExtraHeaders["originator"]
	require.False(t, hasOriginator, "switching from codex to zcode should drop originator")
}
