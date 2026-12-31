package upstream

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/0x5c0f/mcp-hub/internal/config"
	"github.com/0x5c0f/mcp-hub/internal/observability"
	"github.com/0x5c0f/mcp-hub/internal/registry"
	"github.com/0x5c0f/mcp-hub/internal/transport"
)

// RuntimeEntry pairs an upstream config with its instance(s) per scope.
type RuntimeEntry struct {
	Eff       config.EffectiveUpstream
	Instances map[string]*Instance // scope -> instance
	Order     int
}

// Manager owns all upstream instances and their reconciliation.
type Manager struct {
	mu           sync.Mutex
	loaded       *config.Loaded
	entries      map[string]*RuntimeEntry
	instances    map[string]*Instance // by key
	maxProcesses int

	store  *registry.Store
	view   atomic.Pointer[registry.View]
	viewMu sync.Mutex

	procMu    sync.Mutex
	procCount int

	logger   *slog.Logger
	sdkLog   *slog.Logger
	metrics  *observability.Metrics
	version  string
	resolver transport.Resolver

	// OnChange is invoked after the registry view is rebuilt.
	OnChange func()
}

// NewManager creates an upstream manager.
func NewManager(logger *slog.Logger, metrics *observability.Metrics, store *registry.Store, version string) *Manager {
	var sdkLog *slog.Logger
	if logger != nil {
		sdkLog = observability.NewSDKLogger(logLevelFromLogger(logger), "json", 512)
	} else {
		sdkLog = observability.NewSDKLogger("error", "json", 512)
	}
	return &Manager{
		entries:   map[string]*RuntimeEntry{},
		instances: map[string]*Instance{},
		store:     store,
		logger:    logger,
		sdkLog:    sdkLog,
		metrics:   metrics,
		version:   version,
	}
}

// SetResolver injects a custom DNS resolver (for tests).
func (m *Manager) SetResolver(r transport.Resolver) { m.resolver = r }

// Store returns the shared registry store.
func (m *Manager) Store() *registry.Store { return m.store }

// View returns the latest immutable registry view.
func (m *Manager) View() *registry.View { return m.view.Load() }

// Loaded returns the current config snapshot.
func (m *Manager) Loaded() *config.Loaded {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loaded
}

// Reconcile applies a new configuration snapshot, reusing instances by key
// and draining/stopping obsolete ones in the background.
func (m *Manager) Reconcile(loaded *config.Loaded) {
	vals := loaded.Vals

	// Snapshot old state.
	m.mu.Lock()
	oldEntries := m.entries
	oldInstances := m.instances
	m.mu.Unlock()

	newEntries := map[string]*RuntimeEntry{}
	newInstances := map[string]*Instance{}
	newSubs := map[*Instance][]subRef{}
	keptKeys := map[string]bool{}
	createdCount, reusedCount := 0, 0

	profileNames := make([]string, 0, len(loaded.Profiles))
	for p := range loaded.Profiles {
		profileNames = append(profileNames, p)
	}
	sort.Strings(profileNames)

	effective := loaded.Upstreams()
	entryKeys := make([]map[string]string, len(effective))
	baseOwners := map[string]string{}
	for idx := range effective {
		eff := effective[idx]
		u := eff.Config
		if !eff.Enabled {
			continue
		}
		var scopes []string
		if eff.Isolation == "per_profile" {
			for _, p := range profileNames {
				scopes = append(scopes, registry.Scope(eff.Isolation, p))
			}
		} else {
			scopes = []string{registry.Scope("shared", "")}
		}
		rt := &RuntimeEntry{Eff: eff, Instances: map[string]*Instance{}, Order: idx}
		entryKeys[idx] = make(map[string]string, len(scopes))
		policyKey := instancePolicyKey(eff)
		for _, scope := range scopes {
			baseKey := computeInstanceKey(eff, scope, vals)
			key := baseKey
			if ownerPolicy, ok := baseOwners[baseKey]; ok {
				if ownerPolicy != policyKey {
					// Identical launch config but different instance-level
					// policy: keep the first entry on the base key (stable
					// across reloads) and isolate later entries by policy.
					key = derivePolicyInstanceKey(baseKey, policyKey)
				}
			} else {
				baseOwners[baseKey] = policyKey
			}
			entryKeys[idx][scope] = key
			inst := oldInstances[key]
			if inst == nil {
				inst = newInstances[key]
			}
			if inst != nil {
				// reuse (from old pool or an earlier upstream in this same reconcile)
				sp := buildSpec(eff, u.Name, scope, u.Name, vals)
				inst.updatePolicy(sp)
				reusedCount++
			} else {
				sp := buildSpec(eff, u.Name, scope, u.Name, vals)
				inst = newInstance(m, key, sp)
				createdCount++
			}
			keptKeys[key] = true
			newInstances[key] = inst
			raw := append(newSubs[inst], subRef{upstream: u.Name, scope: scope})
			newSubs[inst] = raw
		}
		newEntries[u.Name] = rt
		// fill rt.Instances after loop below
	}
	// Populate rt.Instances with the created/reused instances.
	for idx := range effective {
		eff := effective[idx]
		u := eff.Config
		rt := newEntries[u.Name]
		if rt == nil {
			continue
		}
		var scopes []string
		if eff.Isolation == "per_profile" {
			for _, p := range profileNames {
				scopes = append(scopes, registry.Scope(eff.Isolation, p))
			}
		} else {
			scopes = []string{registry.Scope("shared", "")}
		}
		for _, scope := range scopes {
			key := entryKeys[idx][scope]
			rt.Instances[scope] = newInstances[key]
		}
	}
	// Apply subscriptions to instances before they serve.
	for inst, subs := range newSubs {
		inst.subscribe(subs)
	}

	// Clear registry for upstreams removed or disabled.
	for name := range oldEntries {
		if _, ok := newEntries[name]; !ok {
			m.store.ClearUpstream(name)
		}
	}

	m.procMu.Lock()
	m.maxProcesses = vals.MaxProcesses
	m.procMu.Unlock()

	m.mu.Lock()
	m.loaded = loaded
	m.entries = newEntries
	m.instances = newInstances
	m.mu.Unlock()

	// Stop obsolete instances asynchronously (drain in-flight first).
	drainedCount := 0
	for key, inst := range oldInstances {
		if keptKeys[key] {
			continue
		}
		drainedCount++
		go m.drainAndStop(inst, vals.UpstreamDrainTimeout)
	}

	if m.logger != nil {
		m.logger.Debug("upstream reconcile complete",
			"entries", len(newEntries),
			"instances", len(newInstances),
			"created", createdCount,
			"reused", reusedCount,
			"drained", drainedCount,
			"max_processes", vals.MaxProcesses,
		)
	}
	m.RebuildView()
}

func newInstance(m *Manager, key string, sp *instanceSpec) *Instance {
	i := &Instance{
		mgr:       m,
		key:       key,
		spec:      sp,
		state:     StateUninitialized,
		stoppedCh: make(chan struct{}),
		cooldown:  30 * time.Second,
	}
	if sp.MaxConcurrency > 0 {
		i.sem = make(chan struct{}, sp.MaxConcurrency)
	}
	if m.metrics != nil {
		m.metrics.SetUpstreamState(sp.Label, sp.Transport, StateUninitialized)
		m.metrics.SetCircuit(sp.Label, "closed")
	}
	return i
}

func (i *Instance) updatePolicy(sp *instanceSpec) {
	i.mu.Lock()
	i.spec.CallTimeout = sp.CallTimeout
	i.spec.ListTimeout = sp.ListTimeout
	i.spec.StartupTimeout = sp.StartupTimeout
	i.spec.IdleTimeout = sp.IdleTimeout
	i.spec.KeepAlive = sp.KeepAlive
	i.spec.MaxTools = sp.MaxTools
	i.spec.MaxConcurrency = sp.MaxConcurrency
	i.spec.Grace = sp.Grace
	i.spec.MaxStderrBytes = sp.MaxStderrBytes
	i.spec.Vals = sp.Vals
	if sp.MaxConcurrency > 0 && cap(i.sem) != sp.MaxConcurrency {
		i.sem = make(chan struct{}, sp.MaxConcurrency)
	} else if sp.MaxConcurrency <= 0 && i.sem != nil {
		i.sem = nil
	}
	if sp.KeepAlive && i.idleTimer != nil {
		i.idleTimer.Stop()
		i.idleTimer = nil
	}
	i.mu.Unlock()
}

func (m *Manager) drainAndStop(inst *Instance, timeout time.Duration) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if m.logger != nil {
		m.logger.Debug("draining obsolete upstream instance",
			"upstream", inst.label(),
			"transport", inst.spec.Transport,
			"drain_timeout_ms", timeout.Milliseconds(),
			"busy", inst.Busy(),
		)
	}
	deadline := time.Now().Add(timeout)
	for inst.Busy() > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	inst.Stop()
	if m.logger != nil {
		m.logger.Debug("upstream instance drained", "upstream", inst.label(), "transport", inst.spec.Transport)
	}
	m.mu.Lock()
	if m.instances[inst.key] == inst {
		delete(m.instances, inst.key)
	}
	m.mu.Unlock()
}

// RebuildView rebuilds the immutable registry view and invokes OnChange.
func (m *Manager) RebuildView() *registry.View {
	m.viewMu.Lock()
	m.mu.Lock()
	loaded := m.loaded
	specs := make([]registry.UpstreamSpec, 0, len(m.entries))
	for _, e := range m.entries {
		if !e.Eff.Enabled {
			continue
		}
		specs = append(specs, registry.UpstreamSpec{
			Name:      e.Eff.Config.Name,
			Isolation: e.Eff.Isolation,
			Order:     e.Order,
		})
	}
	var profiles []string
	if loaded != nil {
		for p := range loaded.Profiles {
			profiles = append(profiles, p)
		}
	}
	store := m.store
	m.mu.Unlock()
	v := store.Build(specs, profiles)
	m.view.Store(v)
	m.viewMu.Unlock()
	if m.OnChange != nil {
		m.OnChange()
	}
	return v
}

// InstanceFor returns the runtime entry and instance for an upstream/profile.
func (m *Manager) InstanceFor(upstream, profile string) (*RuntimeEntry, *Instance, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rt := m.entries[upstream]
	if rt == nil || !rt.Eff.Enabled {
		return nil, nil, false
	}
	scope := registry.Scope(rt.Eff.Isolation, profile)
	inst := rt.Instances[scope]
	if inst == nil {
		return rt, nil, false
	}
	return rt, inst, true
}

// CallTool routes a tool call to the proper upstream instance with timeout.
func (m *Manager) CallTool(ctx context.Context, upstream, profile, rawTool string, args map[string]any) (*mcp.CallToolResult, error) {
	rt, inst, ok := m.InstanceFor(upstream, profile)
	if !ok || inst == nil {
		return nil, ErrUnavailable
	}
	tctx, cancel := context.WithTimeout(ctx, rt.Eff.CallTimeout)
	defer cancel()
	return inst.CallTool(tctx, rawTool, args)
}

// EnsureAllForProfile triggers initialisation (tool discovery) for every
// enabled upstream needed by a profile, in parallel, and waits for each
// attempt bounded by list_timeout. Errors are left to individual instances.
func (m *Manager) EnsureAllForProfile(ctx context.Context, profile string) {
	m.mu.Lock()
	type target struct {
		inst      *Instance
		timeout   time.Duration
		upstream  string
		transport string
	}
	var targets []target
	for _, rt := range m.entries {
		if !rt.Eff.Enabled {
			continue
		}
		scope := registry.Scope(rt.Eff.Isolation, profile)
		if inst := rt.Instances[scope]; inst != nil {
			targets = append(targets, target{
				inst:      inst,
				timeout:   rt.Eff.ListTimeout,
				upstream:  rt.Eff.Config.Name,
				transport: rt.Eff.Config.Transport,
			})
		}
	}
	m.mu.Unlock()

	// Tool definitions are cached within TTL; avoid restarting an idle/evicted
	// process just to list tools. Only log when an actual refresh/init is needed.
	var work []target
	for _, t := range targets {
		if !t.inst.cacheFresh() {
			work = append(work, t)
		}
	}
	if len(work) == 0 {
		return
	}
	log := observability.LoggerFromContext(ctx, m.logger)
	if log != nil {
		log.Debug("ensuring upstream tools", "profile", profile, "targets", len(targets), "refresh", len(work))
	}
	var wg sync.WaitGroup
	for _, t := range work {
		wg.Add(1)
		go func(t target) {
			defer wg.Done()
			start := time.Now()
			to := t.timeout
			if to <= 0 {
				to = 30 * time.Second
			}
			cctx, cancel := context.WithTimeout(ctx, to)
			defer cancel()
			_, err := t.inst.ensureReady(cctx)
			if err == nil {
				t.inst.refreshIfStale(cctx)
			}
			if log != nil && log.Enabled(ctx, slog.LevelDebug) {
				attrs := []any{
					"profile", profile,
					"upstream", t.upstream,
					"transport", t.transport,
					"duration_ms", time.Since(start).Milliseconds(),
				}
				if err != nil {
					attrs = append(attrs, "result", "error", "error", sanitizeErr(err))
				} else {
					attrs = append(attrs, "result", "ok")
				}
				log.Debug("upstream ensure complete", attrs...)
			}
		}(t)
	}
	wg.Wait()
}

// PrewarmCritical starts initialisation of all critical upstreams in background.
func (m *Manager) PrewarmCritical(ctx context.Context) {
	m.mu.Lock()
	var insts []*Instance
	for _, rt := range m.entries {
		if !rt.Eff.Config.Critical {
			continue
		}
		for _, inst := range rt.Instances {
			insts = append(insts, inst)
		}
	}
	m.mu.Unlock()
	for _, inst := range insts {
		go func(inst *Instance) {
			cctx, cancel := context.WithTimeout(ctx, inst.startupTimeout())
			defer cancel()
			_, _ = inst.ensureReady(cctx)
		}(inst)
	}
}

// CriticalUnready returns names of critical upstreams that are not ready.
func (m *Manager) CriticalUnready() []string {
	m.mu.Lock()
	entries := make([]*RuntimeEntry, 0, len(m.entries))
	for _, rt := range m.entries {
		if rt.Eff.Config.Critical {
			entries = append(entries, rt)
		}
	}
	m.mu.Unlock()
	var out []string
	for _, rt := range entries {
		for _, inst := range rt.Instances {
			st := inst.State()
			if st != StateReady && st != StateDegraded {
				out = append(out, rt.Eff.Config.Name)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// StopAll stops all instances and waits for them.
func (m *Manager) StopAll(timeout time.Duration) {
	m.mu.Lock()
	insts := make([]*Instance, 0, len(m.instances))
	for _, inst := range m.instances {
		insts = append(insts, inst)
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, inst := range insts {
		wg.Add(1)
		go func(inst *Instance) {
			defer wg.Done()
			inst.Stop()
		}(inst)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

// ---- process slot accounting ----

func (m *Manager) updateProcMetric() {
	if m.metrics == nil {
		return
	}
	m.procMu.Lock()
	n := m.procCount
	m.procMu.Unlock()
	m.metrics.ActiveProcesses.Set(float64(n))
}

func (m *Manager) acquireProcessSlot(req *Instance) error {
	for attempt := 0; attempt < 200; attempt++ {
		m.procMu.Lock()
		if m.procCount < m.maxProcesses {
			m.procCount++
			m.procMu.Unlock()
			if m.logger != nil {
				m.logger.Debug("process slot acquired", "upstream", req.label(), "attempt", attempt)
			}
			m.updateProcMetric()
			return nil
		}
		m.procMu.Unlock()

		// Find an idle evictable instance.
		m.mu.Lock()
		list := make([]*Instance, 0, len(m.instances))
		for _, in := range m.instances {
			list = append(list, in)
		}
		m.mu.Unlock()
		var victim *Instance
		var oldest time.Time
		for _, in := range list {
			if in == req {
				continue
			}
			in.mu.Lock()
			ok := in.hasProcSlot && in.busy == 0 && !in.stopping &&
				(in.state == StateReady || in.state == StateDegraded) &&
				in.session != nil && !in.spec.KeepAlive
			lu := in.lastUsed
			in.mu.Unlock()
			if ok && (victim == nil || lu.Before(oldest)) {
				victim = in
				oldest = lu
			}
		}
		if victim == nil {
			if m.logger != nil {
				m.logger.Debug("process slot denied: no victim", "requester", req.label(), "instances", len(list))
			}
			return ErrProcessLimit
		}
		if m.logger != nil {
			m.logger.Debug("evicting idle instance for process slot", "requester", req.label(), "victim", victim.label())
		}
		victim.reclaim("evicted", StateUninitialized)
	}
	return ErrProcessLimit
}

func (m *Manager) releaseProcessSlot() {
	m.procMu.Lock()
	if m.procCount > 0 {
		m.procCount--
	}
	n := m.procCount
	m.procMu.Unlock()
	if m.logger != nil {
		m.logger.Debug("process slot released", "count", n)
	}
	m.updateProcMetric()
}

func logLevelFromLogger(*slog.Logger) string { return "info" }

var _ = errors.Is
