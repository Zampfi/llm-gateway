package server

import (
	"context"
	"strconv"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
)

// syncedCallbacks wraps the callbacks the HTTP handlers call after a successful config write and
// publishes the change to the other pods. Handlers get this wrapper; the sync listener calls the
// server directly, so a change received from a peer is never published again.
type syncedCallbacks struct {
	ServerCallbacks
	cs *configSync
}

func (w syncedCallbacks) done(ctx context.Context, err error, kind, id string, deleted bool) error {
	if err == nil {
		w.cs.publish(ctx, kind, id, deleted)
	}
	return err
}

func (w syncedCallbacks) ReloadVirtualKey(ctx context.Context, id string) (*tables.TableVirtualKey, error) {
	r, err := w.ServerCallbacks.ReloadVirtualKey(ctx, id)
	return r, w.done(ctx, err, kindVirtualKey, id, false)
}

func (w syncedCallbacks) ReloadVirtualKeys(ctx context.Context, ids []string) error {
	err := w.ServerCallbacks.ReloadVirtualKeys(ctx, ids)
	for _, id := range ids {
		if err = w.done(ctx, err, kindVirtualKey, id, false); err != nil {
			break
		}
	}
	return err
}

func (w syncedCallbacks) RemoveVirtualKey(ctx context.Context, id string) error {
	return w.done(ctx, w.ServerCallbacks.RemoveVirtualKey(ctx, id), kindVirtualKey, id, true)
}

func (w syncedCallbacks) ReloadTeam(ctx context.Context, id string) (*tables.TableTeam, error) {
	r, err := w.ServerCallbacks.ReloadTeam(ctx, id)
	return r, w.done(ctx, err, kindTeam, id, false)
}

func (w syncedCallbacks) RemoveTeam(ctx context.Context, id string) error {
	return w.done(ctx, w.ServerCallbacks.RemoveTeam(ctx, id), kindTeam, id, true)
}

func (w syncedCallbacks) ReloadCustomer(ctx context.Context, id string) (*tables.TableCustomer, error) {
	r, err := w.ServerCallbacks.ReloadCustomer(ctx, id)
	return r, w.done(ctx, err, kindCustomer, id, false)
}

func (w syncedCallbacks) RemoveCustomer(ctx context.Context, id string) error {
	return w.done(ctx, w.ServerCallbacks.RemoveCustomer(ctx, id), kindCustomer, id, true)
}

func (w syncedCallbacks) ReloadModelConfig(ctx context.Context, id string) (*tables.TableModelConfig, error) {
	r, err := w.ServerCallbacks.ReloadModelConfig(ctx, id)
	return r, w.done(ctx, err, kindModelConfig, id, false)
}

func (w syncedCallbacks) RemoveModelConfig(ctx context.Context, id string) error {
	return w.done(ctx, w.ServerCallbacks.RemoveModelConfig(ctx, id), kindModelConfig, id, true)
}

// Provider and key writes: the provider handlers call one of these after every successful write.

func (w syncedCallbacks) ReloadProvider(ctx context.Context, p schemas.ModelProvider, isNew bool) (*tables.TableProvider, error) {
	r, err := w.ServerCallbacks.ReloadProvider(ctx, p, isNew)
	return r, w.done(ctx, err, kindProvider, string(p), false)
}

func (w syncedCallbacks) RemoveProvider(ctx context.Context, p schemas.ModelProvider) error {
	return w.done(ctx, w.ServerCallbacks.RemoveProvider(ctx, p), kindProvider, string(p), true)
}

func (w syncedCallbacks) OnKeyAdded(ctx context.Context, p schemas.ModelProvider, key schemas.Key) error {
	return w.done(ctx, w.ServerCallbacks.OnKeyAdded(ctx, p, key), kindProvider, string(p), false)
}

func (w syncedCallbacks) OnKeyUpdated(ctx context.Context, p schemas.ModelProvider, key schemas.Key) error {
	return w.done(ctx, w.ServerCallbacks.OnKeyUpdated(ctx, p, key), kindProvider, string(p), false)
}

func (w syncedCallbacks) OnKeyDeleted(ctx context.Context, p schemas.ModelProvider, keyID string) error {
	return w.done(ctx, w.ServerCallbacks.OnKeyDeleted(ctx, p, keyID), kindProvider, string(p), false)
}

func (w syncedCallbacks) UpsertPricingOverride(ctx context.Context, o *tables.TablePricingOverride) error {
	return w.done(ctx, w.ServerCallbacks.UpsertPricingOverride(ctx, o), kindPricingOverride, o.ID, false)
}

func (w syncedCallbacks) DeletePricingOverride(ctx context.Context, id string) error {
	return w.done(ctx, w.ServerCallbacks.DeletePricingOverride(ctx, id), kindPricingOverride, id, true)
}

func (w syncedCallbacks) UpsertModelPricingAttributes(ctx context.Context, entries []handlers.ModelPricingAttributesEntry) error {
	return w.done(ctx, w.ServerCallbacks.UpsertModelPricingAttributes(ctx, entries), kindModelCatalog, "", false)
}

func (w syncedCallbacks) ReloadVirtualMCP(ctx context.Context, id uint) (*tables.TableVirtualMCP, error) {
	r, err := w.ServerCallbacks.ReloadVirtualMCP(ctx, id)
	return r, w.done(ctx, err, kindVirtualMCP, strconv.FormatUint(uint64(id), 10), false)
}

func (w syncedCallbacks) RemoveVirtualMCP(ctx context.Context, id uint) error {
	return w.done(ctx, w.ServerCallbacks.RemoveVirtualMCP(ctx, id), kindVirtualMCP, strconv.FormatUint(uint64(id), 10), true)
}

func (w syncedCallbacks) ReloadRoutingRule(ctx context.Context, id string) error {
	return w.done(ctx, w.ServerCallbacks.ReloadRoutingRule(ctx, id), kindRoutingRule, id, false)
}

func (w syncedCallbacks) RemoveRoutingRule(ctx context.Context, id string) error {
	return w.done(ctx, w.ServerCallbacks.RemoveRoutingRule(ctx, id), kindRoutingRule, id, true)
}

func (w syncedCallbacks) ReloadWebhookEndpoint(ctx context.Context, id string) error {
	return w.done(ctx, w.ServerCallbacks.ReloadWebhookEndpoint(ctx, id), kindWebhook, id, false)
}

func (w syncedCallbacks) RemoveWebhookEndpoint(ctx context.Context, id string) error {
	return w.done(ctx, w.ServerCallbacks.RemoveWebhookEndpoint(ctx, id), kindWebhook, id, true)
}
