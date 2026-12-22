package handlers

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/framework/modelcatalog"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"gorm.io/gorm"
)

type catalogWriteTestManager struct {
	ProviderManager
	reloadErr   error
	reloadCalls int
}

func (m *catalogWriteTestManager) ReloadPricing(context.Context) error {
	m.reloadCalls++
	return m.reloadErr
}

type catalogWriteTestStore struct {
	configstore.ConfigStore
	upsertErr error
}

func (s *catalogWriteTestStore) UpsertModelPricingAttributes(ctx context.Context, model, provider string, attrs map[string]string, tx ...*gorm.DB) (int64, error) {
	if s.upsertErr != nil {
		return 0, s.upsertErr
	}
	return s.ConfigStore.UpsertModelPricingAttributes(ctx, model, provider, attrs, tx...)
}

func newCatalogWriteTestHandler(tb testing.TB, upsertErr error) (*ProviderHandler, *catalogWriteTestManager, configstore.ConfigStore) {
	tb.Helper()
	ctx := context.Background()
	cs, err := configstore.NewConfigStore(ctx, &configstore.Config{
		Enabled: true,
		Type:    configstore.ConfigStoreTypeSQLite,
		Config:  &configstore.SQLiteConfig{Path: filepath.Join(tb.TempDir(), "config.db")},
	}, bifrost.NewNoOpLogger())
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = cs.Close(ctx) })
	row := &tables.TableModelPricing{Model: "gpt-test", Provider: "openai", Mode: "chat"}
	if err := cs.UpsertModelPrices(ctx, row); err != nil {
		tb.Fatal(err)
	}
	store := &catalogWriteTestStore{ConfigStore: cs, upsertErr: upsertErr}
	manager := &catalogWriteTestManager{}
	handler := &ProviderHandler{
		config:      &lib.Config{ModelCatalog: &modelcatalog.ModelCatalog{}},
		configStore: store,
		manager:     manager,
	}
	return handler, manager, cs
}

func TestModelCatalogWriteAuditOutcome(t *testing.T) {
	cause := errors.New("pricing refresh unavailable")
	for _, tc := range []struct {
		name      string
		writeErr  error
		reloadErr error
		status    int
		events    int
	}{
		{"success", nil, nil, 204, 1},
		{"write rejected", cause, nil, 500, 0},
		{"committed refresh failed", nil, &lib.SavedNotAppliedError{Err: cause}, 500, 1},
		{"wrapped committed refresh failed", nil, fmt.Errorf("peer refresh: %w", &lib.SavedNotAppliedError{Err: cause}), 500, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, manager, cs := newCatalogWriteTestHandler(t, tc.writeErr)
			manager.reloadErr = tc.reloadErr
			request := newBareRequestCtx()
			request.Request.SetBodyString(`[{"model":" gpt-test ","provider":" openai ","additional_attributes":{"__proto__":"retained","constructor":"","description":"private-description"}}]`)
			handler.upsertModelCatalogEntries(request)
			if request.Response.StatusCode() != tc.status {
				t.Fatalf("status = %d, want %d", request.Response.StatusCode(), tc.status)
			}
			if tc.writeErr == nil {
				rows, err := cs.GetModelPrices(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				if len(rows) != 1 || rows[0].AdditionalAttributes["__proto__"] != "retained" || rows[0].AdditionalAttributes["description"] != "private-description" || rows[0].AdditionalAttributes["constructor"] != "" {
					t.Fatalf("unexpected stored attributes: %#v", rows)
				}
			}
			changes, _ := request.UserValue(configstore.AuditChangesUserValueKey).([]configstore.AuditChange)
			if len(changes) != tc.events {
				t.Fatalf("audit events = %d, want %d", len(changes), tc.events)
			}
			if tc.events == 1 {
				change := changes[0]
				if change.EventName != "model_catalog.updated" || change.TargetType != "model_catalog" || change.TargetID != "model_catalog" {
					t.Fatalf("unexpected audit identity: %#v", change)
				}
			}
		})
	}
}

func TestModelCatalogWriteRejectsInvalidBatchBeforeMutation(t *testing.T) {
	// Malformed JSON, missing model, missing provider, and a bad later entry.
	for _, body := range []string{
		`[`, `[{"provider":"openai"}]`, `[{"model":"gpt-test"}]`,
		`[{"model":"gpt-test","provider":"openai"},{"model":" ","provider":"openai"}]`,
	} {
		t.Run(body, func(t *testing.T) {
			handler, manager, _ := newCatalogWriteTestHandler(t, nil)
			request := newBareRequestCtx()
			request.Request.SetBodyString(body)
			handler.upsertModelCatalogEntries(request)
			if request.Response.StatusCode() != 400 || manager.reloadCalls != 0 {
				t.Fatalf("invalid batch reached mutation: status=%d reloadCalls=%d", request.Response.StatusCode(), manager.reloadCalls)
			}
			if request.UserValue(configstore.AuditChangesUserValueKey) != nil {
				t.Fatal("rejected batch recorded a successful audit event")
			}
		})
	}
}

func TestModelCatalogRefreshErrorUnwrap(t *testing.T) {
	cause := errors.New("refresh unavailable")
	if !errors.Is(&lib.SavedNotAppliedError{Err: cause}, cause) {
		t.Fatal("refresh error lost its underlying cause")
	}
}

func BenchmarkModelCatalogWriteAudit(b *testing.B) {
	handler, _, _ := newCatalogWriteTestHandler(b, nil)
	request := newBareRequestCtx()
	request.Request.SetBodyString(`[{"model":"gpt-test","provider":"openai","additional_attributes":{"description":"model"}}]`)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		request.ResetUserValues()
		request.Response.Reset()
		handler.upsertModelCatalogEntries(request)
	}
}
