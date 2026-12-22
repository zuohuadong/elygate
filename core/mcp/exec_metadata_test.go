package mcp

import (
	"context"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/stretchr/testify/require"
)

func TestMCPToolExecutionMetadataUsesDiscoveredAnnotations(t *testing.T) {
	destructive := true
	config := &schemas.MCPClientConfig{ID: "client-1", Name: "local"}
	discovery := &schemas.MCPDiscovery{Tools: map[string]schemas.ChatTool{
		"local-delete": {
			Annotations: &schemas.MCPToolAnnotations{DestructiveHint: &destructive},
		},
	}}
	m := NewMCPManager(context.Background(), schemas.MCPConfig{}, newTestAccount(config), nil, nil, nil)
	putClient(m, &schemas.MCPClientState{Name: "local", ExecutionConfig: config})
	require.NoError(t, m.discoveryStore.SetDiscovery(context.Background(), config, discovery))
	name := "local-delete"
	metadata := m.mcpToolExecutionMetadata(context.Background(), &schemas.BifrostMCPRequest{
		ClientName: "local",
		ChatAssistantMessageToolCall: &schemas.ChatAssistantMessageToolCall{
			Function: schemas.ChatAssistantMessageToolCallFunction{Name: &name},
		},
	})

	require.Equal(t, schemas.MCPToolRiskHigh, metadata.RiskLevel)
	require.NotNil(t, metadata.DestructiveHint)
	*metadata.DestructiveHint = false
	require.True(t, *discovery.Tools["local-delete"].Annotations.DestructiveHint,
		"hook metadata must not alias the discovered tool annotation")
}
