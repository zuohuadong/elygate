package codexfingerprint

import (
	"testing"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestPlugin(t *testing.T, config *Config) *Plugin {
	t.Helper()
	plugin, err := Init(config, bifrost.NewDefaultLogger(schemas.LogLevelError))
	require.NoError(t, err)
	return plugin
}

func codexRequest(t *testing.T, upstreamURL string) *schemas.BifrostRequest {
	t.Helper()
	return &schemas.BifrostRequest{
		RequestType: schemas.PassthroughStreamRequest,
		PassthroughRequest: &schemas.BifrostPassthroughRequest{
			Method:      "POST",
			Path:        "/backend-api/codex/responses",
			UpstreamURL: upstreamURL,
			Body:        []byte(`{"model":"gpt-5-codex","input":[]}`),
		},
	}
}

func TestInitDefaultsToTheOfficialCodexIdentity(t *testing.T) {
	plugin := newTestPlugin(t, nil)
	headers := plugin.CodexHandshakeHeaders(nil)
	assert.Equal(t, DefaultUserAgent, headers[headerUserAgent])
	assert.Equal(t, DefaultOriginator, headers[headerOriginator])
	assert.Equal(t, DefaultWebsocketBeta, headers[headerOpenAIBeta])
	assert.NotContains(t, headers, headerVersion, "an unset version must not be invented")
}

func TestInitAppliesOverridesAndRefusesHeaderInjection(t *testing.T) {
	plugin := newTestPlugin(t, &Config{UserAgent: " codex_cli_rs/9.9.9 ", Originator: "", Version: "9.9.9", WebsocketBeta: ""})
	headers := plugin.CodexHandshakeHeaders(nil)
	assert.Equal(t, "codex_cli_rs/9.9.9", headers[headerUserAgent], "values are trimmed")
	assert.Equal(t, DefaultOriginator, headers[headerOriginator], "an empty originator keeps the default")
	assert.Equal(t, "9.9.9", headers[headerVersion])
	assert.Equal(t, DefaultWebsocketBeta, headers[headerOpenAIBeta])

	for _, config := range []*Config{
		{UserAgent: "codex_cli_rs/1.0\r\nX-Injected: 1"},
		{Originator: "codex\n"},
		{Version: "1.0\x00"},
	} {
		_, err := Init(config, bifrost.NewDefaultLogger(schemas.LogLevelError))
		require.Error(t, err, "a control character in %+v must be refused", config)
	}
}

func TestInitToleratesAMissingLogger(t *testing.T) {
	plugin, err := Init(nil, nil)
	require.NoError(t, err)
	require.NotNil(t, plugin)
}

func TestPreLLMHookStampsOnlyCodexPassthroughTraffic(t *testing.T) {
	plugin := newTestPlugin(t, &Config{Version: "9.9.9"})
	ctx := schemas.NewBifrostContext(nil, schemas.NoDeadline)

	codex := codexRequest(t, "https://chatgpt.com")
	_, shortCircuit, err := plugin.PreLLMHook(ctx, codex)
	require.NoError(t, err)
	assert.Nil(t, shortCircuit)
	headers, ok := ctx.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
	require.True(t, ok, "the fingerprint must ride the extra-header context key")
	assert.Equal(t, []string{DefaultUserAgent}, headers[headerUserAgent])
	assert.Equal(t, []string{DefaultOriginator}, headers[headerOriginator])
	assert.Equal(t, []string{"9.9.9"}, headers[headerVersion])
	assert.Equal(t, []string{DefaultWebsocketBeta}, headers[headerOpenAIBeta])

	// Another host, another request type and a non-passthrough request stay untouched.
	for name, request := range map[string]*schemas.BifrostRequest{
		"other host":   codexRequest(t, "https://api.openai.com"),
		"suffix trick": codexRequest(t, "https://chatgpt.com.evil.test"),
		"chat request": {RequestType: schemas.ChatCompletionRequest},
	} {
		fresh := schemas.NewBifrostContext(nil, schemas.NoDeadline)
		_, _, err := plugin.PreLLMHook(fresh, request)
		require.NoError(t, err)
		assert.Nil(t, fresh.Value(schemas.BifrostContextKeyExtraHeaders), name)
	}

	// The subdomain of the Codex host is still the Codex lane.
	_, _, err = plugin.PreLLMHook(schemas.NewBifrostContext(nil, schemas.NoDeadline), codexRequest(t, "https://codex.chatgpt.com"))
	require.NoError(t, err)
}

func TestPreLLMHookKeepsHeadersOtherPluginsSet(t *testing.T) {
	plugin := newTestPlugin(t, nil)
	ctx := schemas.NewBifrostContext(nil, schemas.NoDeadline)
	ctx.SetValue(schemas.BifrostContextKeyExtraHeaders, map[string][]string{"X-Existing": {"kept"}})

	_, _, err := plugin.PreLLMHook(ctx, codexRequest(t, "https://chatgpt.com"))
	require.NoError(t, err)
	headers := ctx.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
	assert.Equal(t, []string{"kept"}, headers["X-Existing"])
	assert.Equal(t, []string{DefaultUserAgent}, headers[headerUserAgent])
}

func TestPostLLMHookAndMetadata(t *testing.T) {
	plugin := newTestPlugin(t, nil)
	resp := &schemas.BifrostResponse{}
	bifrostErr := &schemas.BifrostError{}
	gotResp, gotErr, err := plugin.PostLLMHook(nil, resp, bifrostErr)
	require.NoError(t, err)
	assert.Same(t, resp, gotResp)
	assert.Same(t, bifrostErr, gotErr)
	assert.Equal(t, PluginName, plugin.GetName())
	assert.NoError(t, plugin.Cleanup())
	assert.Contains(t, plugin.GetPluginMetadata().DescriptionZh, "Codex")
}

func TestExtraIdentityHeadersReachBothPaths(t *testing.T) {
	plugin := newTestPlugin(t, &Config{Headers: map[string]string{
		"session_id":          "s-1",
		"conversation_id":     "c-1",
		"ChatGPT-Account-ID":  "acct_1",
		" x-codex-client-ver": "0.149.1",
	}})
	headers := plugin.CodexHandshakeHeaders(nil)
	assert.Equal(t, "s-1", headers["session_id"])
	assert.Equal(t, "c-1", headers["conversation_id"])
	assert.Equal(t, "acct_1", headers["ChatGPT-Account-ID"])
	assert.Equal(t, "0.149.1", headers["x-codex-client-ver"], "names and values are trimmed")

	ctx := schemas.NewBifrostContext(nil, schemas.NoDeadline)
	_, _, err := plugin.PreLLMHook(ctx, codexRequest(t, "https://chatgpt.com"))
	require.NoError(t, err)
	extra := ctx.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
	assert.Equal(t, []string{"s-1"}, extra["session_id"])
	assert.Equal(t, []string{"0.149.1"}, extra["x-codex-client-ver"])
}

func TestExtraHeadersOverrideTheNamedOptions(t *testing.T) {
	plugin := newTestPlugin(t, &Config{UserAgent: "codex_cli_rs/1.0.0", Headers: map[string]string{"User-Agent": "codex_cli_rs/2.0.0"}})
	assert.Equal(t, "codex_cli_rs/2.0.0", plugin.CodexHandshakeHeaders(nil)[headerUserAgent])
}

func TestExtraHeadersRefuseTheHeadersTheRelayOwns(t *testing.T) {
	for name, config := range map[string]*Config{
		"authorization":    {Headers: map[string]string{"Authorization": "Bearer x"}},
		"cookie":           {Headers: map[string]string{"cookie": "a=b"}},
		"host":             {Headers: map[string]string{"Host": "evil.test"}},
		"upgrade":          {Headers: map[string]string{"Upgrade": "websocket"}},
		"connection":       {Headers: map[string]string{"Connection": "close"}},
		"content-length":   {Headers: map[string]string{"Content-Length": "1"}},
		"sec-websocket":    {Headers: map[string]string{"Sec-WebSocket-Key": "k"}},
		"origin":           {Headers: map[string]string{"Origin": "https://evil.test"}},
		"empty value":      {Headers: map[string]string{"session_id": "  "}},
		"empty name":       {Headers: map[string]string{" ": "v"}},
		"name with colon":  {Headers: map[string]string{"X-Bad:Name": "v"}},
		"newline in value": {Headers: map[string]string{"session_id": "a\r\nX-Injected: 1"}},
	} {
		_, err := Init(config, bifrost.NewDefaultLogger(schemas.LogLevelError))
		require.Error(t, err, name)
	}
}
