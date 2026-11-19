package server

import (
	"context"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/logstore"
	"github.com/maximhq/bifrost/plugins/codexfingerprint"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
)

// TestLoggingPluginConfigTakesCaptureClientIPFromLogsStore pins that every load of the logging plugin, a reload from the
// stored plugin config included, follows logs_store.capture_client_ip rather than whatever the plugin config carries.
func TestLoggingPluginConfigTakesCaptureClientIPFromLogsStore(t *testing.T) {
	for _, capture := range []bool{true, false} {
		bifrostConfig := &lib.Config{LogsStoreConfig: &logstore.Config{CaptureClientIP: capture}}
		// A stored plugin config, as a PUT /api/plugins/logging reload decodes it: no capture_client_ip, or a stale one.
		for _, stored := range []map[string]any{{}, {"capture_client_ip": !capture}} {
			got, err := loggingPluginConfig(stored, bifrostConfig)
			if err != nil {
				t.Fatalf("loggingPluginConfig(%v): %v", stored, err)
			}
			if got.CaptureClientIP != capture {
				t.Errorf("logs_store capture=%t, stored %v: CaptureClientIP = %t, want %t", capture, stored, got.CaptureClientIP, capture)
			}
		}
	}
	got, err := loggingPluginConfig(map[string]any{"capture_client_ip": true}, &lib.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if got.CaptureClientIP {
		t.Error("without a logs_store config, capture stays off")
	}
}

// TestCodexFingerprintPluginIsBuiltInAndConfigurable pins that the plugin is registered as a
// built-in (so the panel offers it and config.json can enable it) and that its config reaches
// the handshake identity.
func TestCodexFingerprintPluginIsBuiltInAndConfigurable(t *testing.T) {
	if !lib.IsBuiltinPlugin(codexfingerprint.PluginName) {
		t.Fatalf("%s is not in the built-in plugin list", codexfingerprint.PluginName)
	}
	plugin, err := InstantiatePlugin(context.Background(), codexfingerprint.PluginName, nil,
		map[string]any{"user_agent": "codex_cli_rs/1.2.3 (test)", "originator": "codex_cli_rs", "version": "1.2.3"},
		&lib.Config{})
	if err != nil {
		t.Fatalf("instantiate %s: %v", codexfingerprint.PluginName, err)
	}
	defer func() { _ = plugin.Cleanup() }()
	fingerprint, ok := plugin.(schemas.CodexHandshakeFingerprint)
	if !ok {
		t.Fatalf("%s does not implement schemas.CodexHandshakeFingerprint", codexfingerprint.PluginName)
	}
	headers := fingerprint.CodexHandshakeHeaders(nil)
	if headers["User-Agent"] != "codex_cli_rs/1.2.3 (test)" || headers["originator"] != "codex_cli_rs" || headers["version"] != "1.2.3" {
		t.Fatalf("handshake headers = %v", headers)
	}
}
