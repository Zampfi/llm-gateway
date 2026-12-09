package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/framework/postgresconn"
	"github.com/maximhq/bifrost/plugins/governance"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"gorm.io/gorm"
)

// Live config sync across pods that share a Postgres config store. Open-source Bifrost applies a
// UI/API edit only on the pod that handled it; this fills that gap with LISTEN/NOTIFY. A write
// publishes {kind,id,version,origin} on one channel, every other pod re-reads that entity from the
// store through the existing reload, and a one-row config_version table lets a pod that missed
// notifications (Postgres does not queue them for disconnected listeners) detect it and reload.

const (
	configSyncEnv       = "BIFROST_CONFIG_SYNC_POSTGRES" // default off
	configSyncChannel   = "bifrost_config"
	configSyncReconcile = 60 * time.Second
	configSyncApplyTime = 60 * time.Second
	configSyncRetry     = 2 * time.Second
)

const (
	kindModelCatalog    = "model_catalog"
	kindProvider        = "provider"
	kindVirtualKey      = "virtual_key"
	kindTeam            = "team"
	kindCustomer        = "customer"
	kindModelConfig     = "model_config"
	kindPricingOverride = "pricing_override"
	kindVirtualMCP      = "virtual_mcp"
	kindRoutingRule     = "routing_rule"
	kindWebhook         = "webhook_endpoint"
	// kindFullReload tells peers to reload everything from the store. It is sent in place of a
	// change whose own notification failed, so that change still reaches every pod.
	kindFullReload = "full_reload"
)

// configChange is the NOTIFY payload.
type configChange struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Deleted bool   `json:"deleted,omitempty"`
	Version int64  `json:"version"`
	Origin  string `json:"origin"`
}

type configSync struct {
	s       *BifrostHTTPServer
	db      func() *gorm.DB // DB() per call: the pool can be replaced by RefreshConnectionPool
	dsn     string
	origin  string
	applied atomic.Int64 // highest config_version this pod has applied
	applyMu sync.Mutex   // serialises per-entity applies and full reloads
	// publishMu serialises publishes so unpublished is read and cleared by one publish at a time.
	publishMu sync.Mutex
	// unpublished is set when a committed change could not be announced; the next publish (or
	// the reconcile tick) then asks peers for a full reload instead.
	unpublished bool
	// send bumps config_version and notifies in one transaction; replaced in tests.
	send func(ctx context.Context, c configChange) (int64, error)
}

// newConfigSync returns nil unless the switch is on and the config store is Postgres.
func newConfigSync(s *BifrostHTTPServer) *configSync {
	if os.Getenv(configSyncEnv) != "true" || s.Config == nil || s.Config.ConfigStore == nil {
		return nil
	}
	cfg := s.Config.ConfigStoreConfig
	if cfg == nil || cfg.Type != configstore.ConfigStoreTypePostgres {
		logger.Warn("config sync requested but the config store is not postgres; disabled")
		return nil
	}
	pg, ok := cfg.Config.(*postgresconn.Config)
	if !ok || pg.PasswordCommand != nil {
		logger.Warn("config sync does not support password_command postgres configs; disabled")
		return nil
	}
	cs := &configSync{
		s:      s,
		db:     s.Config.ConfigStore.DB,
		dsn:    postgresconn.BuildDSN(pg),
		origin: uuid.NewString(),
	}
	cs.send = cs.sendViaDB
	return cs
}

// start creates the version table, wires the model-catalog hook and runs the listener and the
// periodic reconcile until ctx ends.
func (cs *configSync) start(ctx context.Context) error {
	db := cs.db().WithContext(ctx)
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS config_version (id int PRIMARY KEY CHECK (id = 1), v bigint NOT NULL)`).Error; err != nil {
		return fmt.Errorf("create config_version: %w", err)
	}
	if err := db.Exec(`INSERT INTO config_version (id, v) VALUES (1, 0) ON CONFLICT DO NOTHING`).Error; err != nil {
		return fmt.Errorf("init config_version: %w", err)
	}
	v, err := cs.dbVersion(ctx)
	if err != nil {
		return err
	}
	cs.applied.Store(v)
	if mc := cs.s.Config.ModelCatalog; mc != nil {
		mc.SetAfterSyncHook(func(ctx context.Context) { cs.publish(ctx, kindModelCatalog, "", false) })
	}
	go cs.listenLoop(ctx)
	go cs.reconcileLoop(ctx)
	logger.Info("config sync over postgres LISTEN/NOTIFY enabled (origin %s)", cs.origin)
	return nil
}

func (cs *configSync) dbVersion(ctx context.Context) (int64, error) {
	var v int64
	err := cs.db().WithContext(ctx).Raw(`SELECT v FROM config_version WHERE id = 1`).Scan(&v).Error
	return v, err
}

func (cs *configSync) sendViaDB(ctx context.Context, c configChange) (int64, error) {
	var v int64
	err := cs.db().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Raw(`UPDATE config_version SET v = v + 1 WHERE id = 1 RETURNING v`).Scan(&v).Error; err != nil {
			return err
		}
		c.Version = v
		payload, err := json.Marshal(c)
		if err != nil {
			return err
		}
		return tx.Exec(`SELECT pg_notify(?, ?)`, configSyncChannel, string(payload)).Error
	})
	return v, err
}

// publish runs after a local write has committed. A failure is logged, not returned: the write
// already succeeded. The change is not resent as it was, because a late resend could undo a newer
// change to the same entity; the next publish, or the reconcile tick, asks peers for a full
// reload from the store instead, which is right whatever happened in between.
func (cs *configSync) publish(ctx context.Context, kind, id string, deleted bool) {
	cs.publishMu.Lock()
	defer cs.publishMu.Unlock()
	c := configChange{Kind: kind, ID: id, Deleted: deleted, Origin: cs.origin}
	if cs.unpublished {
		c = configChange{Kind: kindFullReload, Origin: cs.origin}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	v, err := cs.send(ctx, c)
	if err != nil {
		cs.unpublished = true
		logger.Warn("config sync: publish %s/%s failed, peers will get a full reload: %v", c.Kind, c.ID, err)
		return
	}
	cs.unpublished = false
	cs.advance(v)
}

// retryUnpublished announces a change that could not be published, if there is one.
func (cs *configSync) retryUnpublished(ctx context.Context) {
	cs.publishMu.Lock()
	pending := cs.unpublished
	cs.publishMu.Unlock()
	if pending {
		cs.publish(ctx, kindFullReload, "", false)
	}
}

// advance records version v as applied only when it directly follows the last applied one, so a
// gap left by a missed peer notification stays visible to the reconcile.
func (cs *configSync) advance(v int64) { cs.applied.CompareAndSwap(v-1, v) }

func (cs *configSync) listenLoop(ctx context.Context) {
	for ctx.Err() == nil {
		if err := cs.listenOnce(ctx); err != nil && ctx.Err() == nil {
			logger.Warn("config sync: listener stopped: %v; reconnecting", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(configSyncRetry):
		}
	}
}

// listenOnce holds the one dedicated LISTEN connection. It is never used for queries: all reads
// and writes go through the normal pool, because this connection is busy in WaitForNotification.
func (cs *configSync) listenOnce(ctx context.Context) error {
	conn, err := pgx.Connect(ctx, cs.dsn)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, "LISTEN "+configSyncChannel); err != nil {
		return err
	}
	// Anything notified before LISTEN took effect (or while disconnected) is only in the version.
	cs.reconcile(ctx)
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		var c configChange
		if err := json.Unmarshal([]byte(n.Payload), &c); err != nil {
			logger.Warn("config sync: bad payload %q: %v", n.Payload, err)
			continue
		}
		cs.handle(ctx, c)
	}
}

func (cs *configSync) handle(ctx context.Context, c configChange) {
	if c.Origin == cs.origin {
		cs.advance(c.Version) // our own write; already applied locally
		return
	}
	if c.Version <= cs.applied.Load() {
		return // covered by a reload that already ran
	}
	if c.Kind == kindFullReload {
		cs.reconcile(ctx) // the version moved, so this reloads everything
		return
	}
	if c.Version > cs.applied.Load()+1 {
		cs.reconcile(ctx) // a notification was missed
		if c.Version <= cs.applied.Load() {
			return
		}
	}
	cs.applyMu.Lock()
	defer cs.applyMu.Unlock()
	actx, cancel := context.WithTimeout(ctx, configSyncApplyTime)
	defer cancel()
	if err := cs.s.applyConfigChange(actx, c.Kind, c.ID, c.Deleted); err != nil {
		// Leave applied behind so the next reconcile retries with a full reload.
		logger.Error("config sync: apply %s/%s (v%d) failed: %v", c.Kind, c.ID, c.Version, err)
		return
	}
	cs.advance(c.Version)
}

func (cs *configSync) reconcileLoop(ctx context.Context) {
	t := time.NewTicker(configSyncReconcile)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			cs.retryUnpublished(ctx)
			cs.reconcile(ctx)
		}
	}
}

// reconcile does a full reload when config_version is ahead of what this pod applied.
func (cs *configSync) reconcile(ctx context.Context) {
	v, err := cs.dbVersion(ctx)
	if err != nil {
		logger.Warn("config sync: read version failed: %v", err)
		return
	}
	if v <= cs.applied.Load() {
		return
	}
	cs.applyMu.Lock()
	defer cs.applyMu.Unlock()
	if v <= cs.applied.Load() {
		return // a reload that held the lock meanwhile already covered v
	}
	rctx, cancel := context.WithTimeout(ctx, 5*configSyncApplyTime)
	defer cancel()
	logger.Info("config sync: config_version %d is ahead of applied %d; full reload", v, cs.applied.Load())
	if err := cs.s.reloadAllConfig(rctx); err != nil {
		logger.Error("config sync: full reload incomplete, will retry: %v", err)
		return
	}
	cs.applied.Store(v) // v was read before the reload, so a write landing meanwhile stays visible
}

// applyConfigChange re-reads one entity from the store through the existing local reload.
// It never publishes: it calls the server directly, not the publishing callbacks wrapper.
func (s *BifrostHTTPServer) applyConfigChange(ctx context.Context, kind, id string, deleted bool) error {
	var err error
	switch kind {
	case kindModelCatalog:
		if s.Config.ModelCatalog != nil {
			err = s.Config.ModelCatalog.ReloadFromDB(ctx)
		}
	case kindProvider:
		err = s.applyProvider(ctx, schemas.ModelProvider(id), deleted)
	case kindVirtualKey:
		if deleted {
			err = s.RemoveVirtualKey(ctx, id)
		} else {
			_, err = s.ReloadVirtualKey(ctx, id)
		}
	case kindTeam:
		if deleted {
			err = s.RemoveTeam(ctx, id)
		} else {
			_, err = s.ReloadTeam(ctx, id)
		}
	case kindCustomer:
		if deleted {
			err = s.RemoveCustomer(ctx, id)
		} else {
			_, err = s.ReloadCustomer(ctx, id)
		}
	case kindModelConfig:
		if deleted {
			err = s.RemoveModelConfig(ctx, id)
		} else {
			_, err = s.ReloadModelConfig(ctx, id)
		}
	case kindPricingOverride:
		err = s.applyPricingOverride(ctx, id, deleted)
	case kindVirtualMCP:
		var n uint64
		if n, err = strconv.ParseUint(id, 10, 64); err == nil {
			if deleted {
				err = s.RemoveVirtualMCP(ctx, uint(n))
			} else {
				_, err = s.ReloadVirtualMCP(ctx, uint(n))
			}
		}
	case kindRoutingRule:
		if deleted {
			err = s.RemoveRoutingRule(ctx, id)
		} else {
			err = s.ReloadRoutingRule(ctx, id)
		}
	case kindWebhook:
		if deleted {
			err = s.RemoveWebhookEndpoint(ctx, id)
		} else {
			err = s.ReloadWebhookEndpoint(ctx, id)
		}
	default:
		logger.Warn("config sync: unknown kind %q ignored", kind)
	}
	return err
}

// applyProvider mirrors a provider write from the store: apply it (and its keys) in memory and to
// the live client without touching the DB, then run the usual post-write reload (key config,
// model discovery, governance). A provider the store no longer has is removed.
func (s *BifrostHTTPServer) applyProvider(ctx context.Context, provider schemas.ModelProvider, deleted bool) error {
	if !deleted {
		err := s.Config.ApplyProviderFromStore(ctx, provider)
		if err == nil {
			_, err = s.ReloadProvider(ctx, provider, false)
			return err
		}
		if !errors.Is(err, lib.ErrNotFound) {
			return err
		}
	}
	return s.RemoveProvider(ctx, provider)
}

func (s *BifrostHTTPServer) applyPricingOverride(ctx context.Context, id string, deleted bool) error {
	if !deleted {
		o, err := s.Config.ConfigStore.GetPricingOverrideByID(ctx, id)
		if err == nil {
			return s.UpsertPricingOverride(ctx, o)
		}
		if !errors.Is(err, configstore.ErrNotFound) {
			return err
		}
	}
	return s.DeletePricingOverride(ctx, id)
}

// reloadAllConfig re-applies every synced entity from the store and drops what the store no
// longer has. It is the catch-up path for a pod that missed notifications. A kind whose list
// fails is left as it is, never emptied. Virtual MCP definitions deleted while the pod was away
// stay cached until restart: the cache cannot list them.
func (s *BifrostHTTPServer) reloadAllConfig(ctx context.Context) error {
	store := s.Config.ConfigStore
	var errs []error
	apply := func(kind, id string, deleted bool) {
		if err := s.applyConfigChange(ctx, kind, id, deleted); err != nil {
			errs = append(errs, fmt.Errorf("%s/%s: %w", kind, id, err))
		}
	}
	apply(kindModelCatalog, "", false)
	if providers, err := store.GetProvidersConfig(ctx); err != nil {
		errs = append(errs, err)
	} else {
		for p := range providers {
			apply(kindProvider, string(p), false)
		}
		inMemory, _ := s.Config.GetAllProviders()
		for _, p := range inMemory {
			if _, ok := providers[p]; !ok {
				apply(kindProvider, string(p), true)
			}
		}
	}
	gov := s.GetGovernanceData(ctx)
	if gov == nil {
		gov = &governance.GovernanceData{}
	}
	vks, err := store.GetVirtualKeys(ctx)
	syncKind(kindVirtualKey, vks, err, func(r tables.TableVirtualKey) string { return r.ID }, cachedVirtualKeyIDs(gov.VirtualKeys), apply, &errs)
	teams, err := store.GetTeams(ctx, "")
	syncKind(kindTeam, teams, err, func(r tables.TableTeam) string { return r.ID }, slices.Collect(maps.Keys(gov.Teams)), apply, &errs)
	customers, err := store.GetCustomers(ctx)
	syncKind(kindCustomer, customers, err, func(r tables.TableCustomer) string { return r.ID }, slices.Collect(maps.Keys(gov.Customers)), apply, &errs)
	mcs, err := store.GetModelConfigs(ctx)
	syncKind(kindModelConfig, mcs, err, func(r tables.TableModelConfig) string { return r.ID }, rowIDs(gov.ModelConfigs, func(r *tables.TableModelConfig) string { return r.ID }), apply, &errs)
	rules, err := store.GetRoutingRules(ctx)
	syncKind(kindRoutingRule, rules, err, func(r tables.TableRoutingRule) string { return r.ID }, s.cachedRoutingRuleIDs(ctx), apply, &errs)
	vmcps, err := store.GetVirtualMCPs(ctx)
	syncKind(kindVirtualMCP, vmcps, err, func(r tables.TableVirtualMCP) string { return strconv.FormatUint(uint64(r.ID), 10) }, nil, apply, &errs)
	// Pricing overrides and webhook endpoints are replaced as whole sets, which drops deleted rows too.
	if overrides, err := store.GetPricingOverrides(ctx, configstore.PricingOverrideFilters{}); err != nil {
		errs = append(errs, fmt.Errorf("list %s: %w", kindPricingOverride, err))
	} else if s.Config.ModelCatalog != nil {
		if err := s.Config.ModelCatalog.SetPricingOverrides(overrides); err != nil {
			errs = append(errs, fmt.Errorf("set %s: %w", kindPricingOverride, err))
		}
	}
	if hooks, err := store.GetWebhookEndpoints(ctx); err != nil {
		errs = append(errs, fmt.Errorf("list %s: %w", kindWebhook, err))
	} else {
		s.Config.ReplaceWebhookEndpoints(hooks)
	}
	return errors.Join(errs...)
}

// cachedVirtualKeyIDs lists the virtual key row IDs held in memory. The governance map is keyed by
// each key's secret value (twice while a key rotates), so the IDs come from the values.
func cachedVirtualKeyIDs(virtualKeys map[string]*tables.TableVirtualKey) []string {
	ids := make(map[string]struct{}, len(virtualKeys))
	for _, vk := range virtualKeys {
		if vk != nil {
			ids[vk.ID] = struct{}{}
		}
	}
	return slices.Collect(maps.Keys(ids))
}

// cachedRoutingRuleIDs lists the routing rules this pod holds in memory, or none without the plugin.
func (s *BifrostHTTPServer) cachedRoutingRuleIDs(ctx context.Context) []string {
	routingPlugin, err := s.getRoutingPlugin()
	if err != nil {
		return nil
	}
	return rowIDs(routingPlugin.GetRuleStore().GetAllRules(ctx), func(r *tables.TableRoutingRule) string { return r.ID })
}

// syncKind re-applies every stored row of one kind, then removes the ids held in memory that the
// store no longer lists. Nothing is removed when the list failed.
func syncKind[T any](kind string, stored []T, listErr error, idOf func(T) string, inMemory []string, apply func(kind, id string, deleted bool), errs *[]error) {
	if listErr != nil {
		*errs = append(*errs, fmt.Errorf("list %s: %w", kind, listErr))
		return
	}
	storedIDs := make(map[string]struct{}, len(stored))
	for _, r := range stored {
		storedIDs[idOf(r)] = struct{}{}
		apply(kind, idOf(r), false)
	}
	for _, id := range inMemory {
		if _, ok := storedIDs[id]; !ok {
			apply(kind, id, true)
		}
	}
}

func rowIDs[T any](rows []T, idOf func(T) string) []string {
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, idOf(r))
	}
	return ids
}
