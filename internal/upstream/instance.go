package upstream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/0x5c0f/mcp-hub/internal/config"
	"github.com/0x5c0f/mcp-hub/internal/observability"
	"github.com/0x5c0f/mcp-hub/internal/registry"
	"github.com/0x5c0f/mcp-hub/internal/transport"
)

type subRef struct {
	upstream string
	scope    string
}

// Instance is one shared runtime upstream instance (process/connection).
type Instance struct {
	mgr  *Manager
	key  string
	spec *instanceSpec

	mu sync.Mutex

	state      string
	session    *mcp.ClientSession
	client     *mcp.Client
	ready      chan struct{}
	initErr    error
	initCancel context.CancelFunc

	tools   []*mcp.Tool
	toolsAt time.Time
	stale   bool

	subs []subRef
	refs int
	busy int

	lastUsed  time.Time
	idleTimer *time.Timer
	stopping  bool

	allowPrivateWarnOnce sync.Once
	stoppedCh            chan struct{}
	stopOnce             sync.Once

	initAttempts  int
	cooldownUntil time.Time
	backoff       time.Duration

	// circuit breaker
	breaker   breakerState
	failures  int
	openUntil time.Time
	cooldown  time.Duration
	halfProbe bool

	sem chan struct{}

	hasProcSlot bool
	procSlot    uint64
	procSlotSeq uint64
	gen         uint64
}

func (i *Instance) label() string { return i.spec.Label }

func (i *Instance) startupTimeout() time.Duration {
	i.mu.Lock()
	defer i.mu.Unlock()
	return time.Duration(i.spec.StartupTimeout)
}

func (i *Instance) listTimeout() time.Duration {
	i.mu.Lock()
	defer i.mu.Unlock()
	return time.Duration(i.spec.ListTimeout)
}

func (i *Instance) maxTools() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.spec.MaxTools
}

func (i *Instance) values() config.Values {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.spec.Vals
}

func (i *Instance) semaphore() chan struct{} {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.sem
}

func (i *Instance) setStateLocked(state string) {
	if i.state == state {
		return
	}
	prev := i.state
	i.state = state
	if i.mgr != nil && i.mgr.logger != nil {
		i.mgr.logger.Debug("upstream state changed",
			"upstream", i.label(),
			"transport", i.spec.Transport,
			"from", prev,
			"to", state,
		)
	}
	if i.mgr != nil && i.mgr.metrics != nil {
		i.mgr.metrics.SetUpstreamState(i.label(), i.spec.Transport, state)
	}
}

func (i *Instance) State() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.state
}

// subscribe replaces the upstream/scope subscriptions of this instance.
func (i *Instance) subscribe(subs []subRef) {
	i.mu.Lock()
	i.subs = append([]subRef(nil), subs...)
	i.refs = len(subs)
	i.mu.Unlock()
}

func (i *Instance) subsCopy() []subRef {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]subRef(nil), i.subs...)
}

// ensureReady returns a live session, initialising if needed.
func (i *Instance) ensureReady(ctx context.Context) (*mcp.ClientSession, error) {
	for {
		i.mu.Lock()
		if i.stopping || i.state == StateStopping || i.state == StateStopped {
			i.mu.Unlock()
			return nil, ErrStopped
		}
		if i.session != nil && (i.state == StateReady || i.state == StateDegraded) {
			s := i.session
			i.mu.Unlock()
			return s, nil
		}
		if i.ready != nil {
			ch := i.ready
			i.mu.Unlock()
			select {
			case <-ch:
				i.mu.Lock()
				if i.session != nil && (i.state == StateReady || i.state == StateDegraded) {
					s := i.session
					i.mu.Unlock()
					return s, nil
				}
				err := i.initErr
				if err == nil {
					if i.stopping || i.state == StateStopped {
						err = ErrStopped
					} else {
						err = ErrUnavailable
					}
				}
				i.mu.Unlock()
				return nil, err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		now := time.Now()
		// Breaker open gate (half-open probe ownership is managed by
		// beforeRequest/CallTool; ensureReady only refuses while cooling down).
		if i.breaker == breakerOpen && now.Before(i.openUntil) {
			i.mu.Unlock()
			return nil, ErrCircuitOpen
		}
		if i.state == StateFailed && now.Before(i.cooldownUntil) && i.breaker != breakerHalfOpen {
			err := i.initErr
			if err == nil {
				err = ErrUnavailable
			}
			i.mu.Unlock()
			return nil, err
		}
		// start initialisation
		ch := make(chan struct{})
		i.ready = ch
		i.initErr = nil
		ictx, cancel := context.WithTimeout(context.Background(), time.Duration(i.spec.StartupTimeout))
		i.initCancel = cancel
		i.setStateLocked(StateInitializing)
		i.mu.Unlock()
		go i.initialize(ictx, ch)
		select {
		case <-ch:
			i.mu.Lock()
			if i.session != nil && (i.state == StateReady || i.state == StateDegraded) {
				s := i.session
				i.mu.Unlock()
				return s, nil
			}
			err := i.initErr
			if err == nil {
				if i.stopping || i.state == StateStopped {
					err = ErrStopped
				} else {
					err = ErrUnavailable
				}
			}
			i.mu.Unlock()
			return nil, err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (i *Instance) initialize(ctx context.Context, ready chan struct{}) {
	started := time.Now()
	// Acquire process slot for stdio before starting.
	if i.spec.isStdio() {
		if err := i.mgr.acquireProcessSlot(i); err != nil {
			i.finishInit(ready, err, nil, nil)
			return
		}
		i.mu.Lock()
		if i.stopping {
			i.mu.Unlock()
			i.mgr.releaseProcessSlot()
			i.finishInit(ready, ErrStopped, nil, nil)
			return
		}
		i.hasProcSlot = true
		i.procSlotSeq++
		i.procSlot = i.procSlotSeq
		i.mu.Unlock()
		if i.mgr.metrics != nil {
			i.mgr.metrics.ProcessStartsTotal.WithLabelValues(i.label(), "attempt").Inc()
		}
	}

	var tr mcp.Transport
	switch i.spec.Transport {
	case "stdio":
		tr = &transport.StdioTransport{
			Path:           i.spec.Path,
			Args:           i.spec.Args,
			Dir:            i.spec.Dir,
			Env:            i.spec.Env,
			Grace:          time.Duration(i.spec.Grace),
			MaxStderrBytes: i.spec.MaxStderrBytes,
			Logger:         i.mgr.logger,
			Upstream:       i.label(),
		}
	case "streamable_http", "sse":
		if i.spec.AllowPrivate && i.mgr != nil && i.mgr.logger != nil {
			i.allowPrivateWarnOnce.Do(func() {
				if u, perr := url.Parse(i.spec.URL); perr == nil {
					port := u.Port()
					if port == "" {
						if u.Scheme == "https" {
							port = "443"
						} else {
							port = "80"
						}
					}
					i.mgr.logger.Warn("upstream allow_private enabled",
						"upstream", i.label(),
						"transport", i.spec.Transport,
						"host", u.Hostname(),
						"port", port,
					)
				}
			})
		}
		built, err := transport.BuildUpstreamTransport(transport.UpstreamHTTPOptions{
			Transport:    i.spec.Transport,
			URL:          i.spec.URL,
			Headers:      i.spec.Headers,
			AllowPrivate: i.spec.AllowPrivate,
			Vals:         i.values(),
			Resolver:     i.mgr.resolver,
		})
		if err != nil {
			i.finishInit(ready, fmt.Errorf("%w: %w", ErrUnavailable, err), nil, nil)
			return
		}
		tr = built
	default:
		i.finishInit(ready, fmt.Errorf("%w: unsupported transport", ErrUnavailable), nil, nil)
		return
	}

	stopWatch := make(chan struct{})
	var watchOnce sync.Once
	stopWatcher := func() { watchOnce.Do(func() { close(stopWatch) }) }
	defer stopWatcher()
	go func() {
		select {
		case <-ctx.Done():
			// If initialization already succeeded and stopWatcher closed before
			// cancelInit(), a simultaneous ctx.Done() must not abort the session.
			select {
			case <-stopWatch:
				return
			default:
			}
			if ab, ok := tr.(interface{ Abort() }); ok {
				ab.Abort()
			}
		case <-stopWatch:
		}
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "mcp-hub", Version: i.mgr.version}, &mcp.ClientOptions{
		Capabilities:           &mcp.ClientCapabilities{},
		MultiRoundTrip:         &mcp.MultiRoundTripOptions{Disabled: true},
		Logger:                 i.mgr.sdkLog,
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) { i.onToolListChanged() },
	})
	session, err := client.Connect(ctx, tr, nil)
	if err != nil {
		if i.mgr.metrics != nil {
			i.mgr.metrics.ProcessStartsTotal.WithLabelValues(i.label(), "error").Inc()
		}
		i.finishInit(ready, fmt.Errorf("%w: %w", ErrUnavailable, err), nil, nil)
		return
	}
	connectDur := time.Since(started)
	listStart := time.Now()
	lctx, cancel := context.WithTimeout(context.Background(), i.listTimeout())
	tools, err := i.listAllSerialized(lctx, session)
	cancel()
	listDur := time.Since(listStart)
	if err != nil {
		_ = session.Close()
		if i.mgr.metrics != nil {
			i.mgr.metrics.ProcessStartsTotal.WithLabelValues(i.label(), "error").Inc()
		}
		i.finishInit(ready, fmt.Errorf("%w: tools/list: %w", ErrUnavailable, err), nil, nil)
		return
	}
	// Check stopping before publishing.
	i.mu.Lock()
	if i.stopping {
		i.mu.Unlock()
		_ = session.Close()
		i.releaseSlot()
		i.finishInit(ready, ErrStopped, nil, nil)
		return
	}
	i.session = session
	i.client = client
	i.tools = tools
	i.toolsAt = time.Now()
	i.stale = false
	i.initErr = nil
	i.initAttempts = 0
	i.cooldownUntil = time.Time{}
	i.gen++
	i.recordSuccessLocked()
	i.setStateLocked(StateReady)
	cancelInit := i.initCancel
	i.initCancel = nil
	closeReady := ready
	if i.ready == closeReady {
		i.ready = nil
	}
	i.mu.Unlock()
	stopWatcher()
	if i.mgr.metrics != nil {
		i.mgr.metrics.ProcessStartsTotal.WithLabelValues(i.label(), "ok").Inc()
	}
	// Publish tools before waking waiters so their subsequent view reads see them.
	i.publishTools(tools)
	if i.mgr != nil && i.mgr.logger != nil {
		i.mgr.logger.Debug("upstream initialized",
			"upstream", i.label(),
			"transport", i.spec.Transport,
			"tools", len(tools),
			"connect_ms", connectDur.Milliseconds(),
			"list_ms", listDur.Milliseconds(),
			"duration_ms", time.Since(started).Milliseconds(),
		)
	}
	if cancelInit != nil {
		cancelInit()
	}
	if closeReady != nil {
		close(closeReady)
	}
	// Start the idle timer if no one is using the instance right now.
	i.mu.Lock()
	if i.busy == 0 && !i.stopping && !i.spec.KeepAlive && i.spec.IdleTimeout > 0 &&
		(i.state == StateReady || i.state == StateDegraded) && i.idleTimer == nil {
		i.idleTimer = time.AfterFunc(time.Duration(i.spec.IdleTimeout), i.onIdle)
	}
	i.mu.Unlock()
}

func (i *Instance) finishInit(ready chan struct{}, err error, session *mcp.ClientSession, _ any) {
	now := time.Now()
	i.mu.Lock()
	if err != nil {
		i.initErr = err
		if errors.Is(err, ErrProcessLimit) || errors.Is(err, ErrStopped) {
			// Capacity/local stop errors are not upstream infrastructure
			// failures: do not trip the breaker or enter cooldown.
			if !i.stopping {
				i.setStateLocked(StateUninitialized)
			}
		} else {
			i.initAttempts++
			// backoff
			if i.backoff <= 0 {
				i.backoff = time.Second
			}
			cd := i.backoff
			if cd > 60*time.Second {
				cd = 60 * time.Second
			}
			i.cooldownUntil = now.Add(cd)
			i.backoff *= 2
			if i.backoff > 60*time.Second {
				i.backoff = 60 * time.Second
			}
			i.recordInfraFailureLocked()
			if !i.stopping {
				i.setStateLocked(StateFailed)
			}
		}
	}
	cancelInit := i.initCancel
	i.initCancel = nil
	closeReady := i.ready
	i.ready = nil
	i.mu.Unlock()
	if cancelInit != nil {
		cancelInit()
	}
	if closeReady != nil {
		close(closeReady)
	}
	if err != nil && i.mgr != nil && i.mgr.logger != nil {
		i.mgr.logger.Warn("upstream initialisation failed",
			"upstream", i.label(),
			"transport", i.spec.Transport,
			"error", sanitizeErr(err),
		)
	}
	// release process slot if still held and no session (failed start/connect)
	i.mu.Lock()
	token := i.procSlot
	release := err != nil && i.hasProcSlot
	i.mu.Unlock()
	if release {
		i.releaseSlotToken(token)
	}
}

func (i *Instance) releaseSlot() {
	i.mu.Lock()
	token := i.procSlot
	i.mu.Unlock()
	i.releaseSlotToken(token)
}

// releaseSlotToken releases the process slot only if it still belongs to token,
// preventing a late async cleanup from releasing a newly acquired session slot.
func (i *Instance) releaseSlotToken(token uint64) {
	i.mu.Lock()
	if !i.hasProcSlot || token == 0 || i.procSlot != token {
		i.mu.Unlock()
		return
	}
	i.hasProcSlot = false
	i.procSlot = 0
	i.mu.Unlock()
	i.mgr.releaseProcessSlot()
}

// listAllSerialized acquires the per-instance concurrency semaphore around a list call.
func (i *Instance) listAllSerialized(ctx context.Context, session *mcp.ClientSession) ([]*mcp.Tool, error) {
	sem := i.semaphore()
	if sem != nil {
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return i.listAll(ctx, session)
}

func (i *Instance) listAll(ctx context.Context, session *mcp.ClientSession) ([]*mcp.Tool, error) {
	var all []*mcp.Tool
	cursor := ""
	for page := 0; page < 50; page++ {
		var p *mcp.ListToolsParams
		if cursor != "" {
			p = &mcp.ListToolsParams{Cursor: cursor}
		}
		res, err := session.ListTools(ctx, p)
		if err != nil {
			return nil, err
		}
		if res == nil {
			break
		}
		for _, t := range res.Tools {
			if t == nil {
				continue
			}
			all = append(all, t)
			if mt := i.maxTools(); mt > 0 && len(all) >= mt {
				return all, nil
			}
		}
		if res.NextCursor == "" || res.NextCursor == cursor {
			break
		}
		cursor = res.NextCursor
	}
	return all, nil
}

func (i *Instance) publishTools(tools []*mcp.Tool) {
	subs := i.subsCopy()
	i.mu.Lock()
	lim := registry.Limits{
		MaxTools:            i.spec.MaxTools,
		MaxSchemaBytes:      i.spec.Vals.MaxSchemaBytes,
		MaxDescriptionBytes: i.spec.Vals.MaxDescriptionBytes,
	}
	i.mu.Unlock()
	for _, sub := range subs {
		dropped := i.mgr.store.SetTools(sub.upstream, sub.scope, tools, lim)
		if dropped > 0 {
			i.mgr.logger.Warn("dropped invalid or excessive upstream tools", "upstream", sub.upstream, "dropped", dropped)
		}
		if i.mgr.metrics != nil {
			i.mgr.metrics.SetTools(sub.upstream, len(tools)-dropped, 0)
		}
	}
	i.mgr.RebuildView()
}

// refreshIfStale refreshes the upstream tool list when the cache TTL elapsed.
func (i *Instance) refreshIfStale(ctx context.Context) {
	i.mu.Lock()
	if i.stopping || i.session == nil || (i.state != StateReady && i.state != StateDegraded) {
		i.mu.Unlock()
		return
	}
	ttl := i.spec.Vals.ListTTL
	if ttl <= 0 || !i.toolsAt.IsZero() && time.Since(i.toolsAt) < ttl {
		i.mu.Unlock()
		return
	}
	session := i.session
	listTO := time.Duration(i.spec.ListTimeout)
	i.mu.Unlock()
	start := time.Now()
	lctx, cancel := context.WithTimeout(ctx, listTO)
	defer cancel()
	tools, err := i.listAllSerialized(lctx, session)
	if err != nil {
		i.mu.Lock()
		if i.session == session && !i.stopping {
			i.stale = true
			if i.state == StateReady {
				i.setStateLocked(StateDegraded)
			}
		}
		i.mu.Unlock()
		if i.mgr != nil && i.mgr.logger != nil && i.mgr.logger.Enabled(ctx, slog.LevelDebug) {
			i.mgr.logger.Debug("upstream tools refresh failed",
				"upstream", i.label(),
				"transport", i.spec.Transport,
				"trigger", "ttl",
				"duration_ms", time.Since(start).Milliseconds(),
				"error", sanitizeErr(err),
			)
		}
		return
	}
	i.mu.Lock()
	if i.session != session || i.stopping {
		i.mu.Unlock()
		return
	}
	i.tools = tools
	i.toolsAt = time.Now()
	i.stale = false
	if i.state == StateDegraded {
		i.setStateLocked(StateReady)
	}
	i.mu.Unlock()
	i.publishTools(tools)
	if i.mgr != nil && i.mgr.logger != nil && i.mgr.logger.Enabled(ctx, slog.LevelDebug) {
		i.mgr.logger.Debug("upstream tools refreshed",
			"upstream", i.label(),
			"transport", i.spec.Transport,
			"trigger", "ttl",
			"tools", len(tools),
			"duration_ms", time.Since(start).Milliseconds(),
		)
	}
}

func (i *Instance) onToolListChanged() {
	go func() {
		i.mu.Lock()
		if i.stopping || i.session == nil {
			i.mu.Unlock()
			return
		}
		session := i.session
		listTO := time.Duration(i.spec.ListTimeout)
		i.mu.Unlock()
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), listTO)
		defer cancel()
		tools, err := i.listAllSerialized(ctx, session)
		if err != nil {
			i.mu.Lock()
			if !i.stopping && i.session == session {
				i.stale = true
				if i.state == StateReady {
					i.setStateLocked(StateDegraded)
				}
				i.recordInfraFailureLocked()
			}
			i.mu.Unlock()
			if i.mgr != nil && i.mgr.logger != nil && i.mgr.logger.Enabled(ctx, slog.LevelDebug) {
				i.mgr.logger.Debug("upstream tools refresh failed",
					"upstream", i.label(),
					"transport", i.spec.Transport,
					"trigger", "notifications/tools/list_changed",
					"duration_ms", time.Since(start).Milliseconds(),
					"error", sanitizeErr(err),
				)
			}
			return
		}
		i.mu.Lock()
		if i.stopping || i.session != session {
			i.mu.Unlock()
			return
		}
		i.tools = tools
		i.toolsAt = time.Now()
		i.stale = false
		if i.state == StateDegraded {
			i.setStateLocked(StateReady)
		}
		i.mu.Unlock()
		i.publishTools(tools)
		if i.mgr != nil && i.mgr.logger != nil && i.mgr.logger.Enabled(ctx, slog.LevelDebug) {
			i.mgr.logger.Debug("upstream tools refreshed",
				"upstream", i.label(),
				"transport", i.spec.Transport,
				"trigger", "notifications/tools/list_changed",
				"tools", len(tools),
				"duration_ms", time.Since(start).Milliseconds(),
			)
		}
	}()
}

// ---- breaker helpers ----

func (i *Instance) beforeRequest() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	now := time.Now()
	switch i.breaker {
	case breakerOpen:
		if now.Before(i.openUntil) {
			return ErrCircuitOpen
		}
		i.breaker = breakerHalfOpen
		i.halfProbe = true
		if i.mgr != nil && i.mgr.metrics != nil {
			i.mgr.metrics.SetCircuit(i.label(), i.breaker.String())
		}
		if i.mgr != nil && i.mgr.logger != nil {
			i.mgr.logger.Debug("circuit breaker half-open", "upstream", i.label(), "transport", i.spec.Transport)
		}
		return nil
	case breakerHalfOpen:
		if i.halfProbe {
			return ErrCircuitOpen
		}
		i.halfProbe = true
		return nil
	}
	return nil
}

// releaseProbe clears half-open probe ownership when a request ends without
// a definitive success/failure outcome (e.g., downstream cancellation/timeout).
func (i *Instance) releaseProbe() {
	i.mu.Lock()
	if i.breaker == breakerHalfOpen {
		i.halfProbe = false
	}
	i.mu.Unlock()
}

func (i *Instance) recordSuccessLocked() {
	if i.cooldown <= 0 {
		i.cooldown = 30 * time.Second
	}
	if i.breaker != breakerClosed || i.failures != 0 {
		prev := i.breaker
		i.breaker = breakerClosed
		if i.mgr != nil && i.mgr.metrics != nil {
			i.mgr.metrics.SetCircuit(i.label(), i.breaker.String())
		}
		if prev != breakerClosed && i.mgr != nil && i.mgr.logger != nil {
			i.mgr.logger.Debug("circuit breaker closed",
				"upstream", i.label(),
				"transport", i.spec.Transport,
				"previous", prev.String(),
			)
		}
	}
	i.failures = 0
	i.halfProbe = false
	i.cooldown = 30 * time.Second
	i.openUntil = time.Time{}
}

func (i *Instance) recordInfraFailureLocked() {
	i.halfProbe = false
	if i.cooldown <= 0 {
		i.cooldown = 30 * time.Second
	}
	i.failures++
	if i.breaker == breakerHalfOpen || i.failures >= 5 {
		prev := i.breaker
		i.breaker = breakerOpen
		i.openUntil = time.Now().Add(i.cooldown)
		retryAfter := time.Until(i.openUntil)
		i.cooldown *= 2
		if i.cooldown > 5*time.Minute {
			i.cooldown = 5 * time.Minute
		}
		if i.mgr != nil && i.mgr.metrics != nil {
			i.mgr.metrics.SetCircuit(i.label(), i.breaker.String())
			if i.mgr.metrics.UpstreamErrors != nil {
				i.mgr.metrics.UpstreamErrors.WithLabelValues(i.label(), i.spec.Transport, "circuit_open").Inc()
			}
		}
		if i.mgr != nil && i.mgr.logger != nil {
			i.mgr.logger.Debug("circuit breaker opened",
				"upstream", i.label(),
				"transport", i.spec.Transport,
				"previous", prev.String(),
				"failures", i.failures,
				"retry_after_ms", retryAfter.Milliseconds(),
			)
		}
	}
}

func (i *Instance) recordInfraFailure(err error, reason string) {
	i.mu.Lock()
	i.recordInfraFailureLocked()
	i.mu.Unlock()
	if i.mgr != nil && i.mgr.metrics != nil && reason != "" {
		i.mgr.metrics.UpstreamErrors.WithLabelValues(i.label(), i.spec.Transport, reason).Inc()
	}
}

func (i *Instance) recordSuccess() {
	i.mu.Lock()
	i.recordSuccessLocked()
	i.mu.Unlock()
}

// ---- usage / idle ----

func (i *Instance) use() {
	i.mu.Lock()
	i.busy++
	i.lastUsed = time.Now()
	if i.idleTimer != nil {
		i.idleTimer.Stop()
		i.idleTimer = nil
	}
	i.mu.Unlock()
}

func (i *Instance) done() {
	i.mu.Lock()
	i.busy--
	if i.busy < 0 {
		i.busy = 0
	}
	i.lastUsed = time.Now()
	shouldIdle := i.busy == 0 && !i.stopping && !i.spec.KeepAlive && i.spec.IdleTimeout > 0 &&
		(i.state == StateReady || i.state == StateDegraded) && i.idleTimer == nil
	if shouldIdle {
		d := time.Duration(i.spec.IdleTimeout)
		i.idleTimer = time.AfterFunc(d, i.onIdle)
	}
	i.mu.Unlock()
}

func (i *Instance) onIdle() {
	i.mu.Lock()
	if i.busy > 0 || i.stopping || i.spec.KeepAlive || (i.state != StateReady && i.state != StateDegraded) {
		i.idleTimer = nil
		i.mu.Unlock()
		return
	}
	i.idleTimer = nil
	i.mu.Unlock()
	i.reclaim("idle", StateUninitialized)
}

// reclaim closes the session/process but keeps the instance in the pool
// (state becomes newState). Used for idle reclamation and process-limit eviction.
func (i *Instance) reclaim(reason, newState string) {
	i.mu.Lock()
	if i.stopping {
		i.mu.Unlock()
		return
	}
	if i.busy > 0 {
		i.mu.Unlock()
		return
	}
	session := i.session
	i.session = nil
	i.client = nil
	i.gen++
	i.initErr = nil
	if i.idleTimer != nil {
		i.idleTimer.Stop()
		i.idleTimer = nil
	}
	if i.ready != nil && i.initCancel != nil {
		i.initCancel()
	}
	i.setStateLocked(newState)
	if sessions := session; sessions != nil {
		// close outside lock
		i.mu.Unlock()
		if i.mgr != nil && i.mgr.logger != nil {
			i.mgr.logger.Debug("upstream instance reclaimed",
				"upstream", i.label(),
				"transport", i.spec.Transport,
				"reason", reason,
				"to_state", newState,
			)
		}
		_ = sessions.Close()
		i.releaseSlot()
		return
	}
	i.mu.Unlock()
	if i.mgr != nil && i.mgr.logger != nil {
		i.mgr.logger.Debug("upstream instance reclaimed",
			"upstream", i.label(),
			"transport", i.spec.Transport,
			"reason", reason,
			"to_state", newState,
		)
	}
	i.releaseSlot()
	if i.mgr != nil && i.mgr.metrics != nil {
		i.mgr.metrics.UpstreamErrors.WithLabelValues(i.label(), i.spec.Transport, reason).Inc()
	}
}

// cacheFresh reports whether the instance has a cached tool list within TTL.
func (i *Instance) cacheFresh() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.toolsAt.IsZero() {
		return false
	}
	ttl := i.spec.Vals.ListTTL
	return ttl > 0 && time.Since(i.toolsAt) < ttl
}

// Busy returns the number of in-flight operations.
func (i *Instance) Busy() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.busy
}

// Stop terminates the instance permanently.
func (i *Instance) Stop() {
	i.stopOnce.Do(func() {
		i.mu.Lock()
		i.stopping = true
		wasRunning := i.state == StateStopping || i.state == StateStopped
		i.setStateLocked(StateStopping)
		if i.idleTimer != nil {
			i.idleTimer.Stop()
			i.idleTimer = nil
		}
		session := i.session
		i.session = nil
		i.client = nil
		if i.initCancel != nil {
			i.initCancel()
		}
		ready := i.ready
		i.gen++
		i.mu.Unlock()
		if ready != nil {
			select {
			case <-ready:
			case <-time.After(2 * time.Second):
			}
		}
		if session != nil {
			_ = session.Close()
		}
		i.releaseSlot()
		i.mu.Lock()
		i.setStateLocked(StateStopped)
		if !wasRunning {
			close(i.stoppedCh)
		}
		i.mu.Unlock()
		if i.mgr != nil && i.mgr.logger != nil {
			i.mgr.logger.Debug("upstream instance stopped", "upstream", i.label(), "transport", i.spec.Transport)
		}
	})
}

// CallTool invokes a raw upstream tool.
func (i *Instance) CallTool(ctx context.Context, rawTool string, args map[string]any) (*mcp.CallToolResult, error) {
	if err := i.beforeRequest(); err != nil {
		return nil, err
	}
	settled := false
	defer func() {
		if !settled {
			i.releaseProbe()
		}
	}()
	i.use()
	defer i.done()

	session, err := i.ensureReady(ctx)
	if err != nil {
		if errors.Is(err, ErrStopped) || errors.Is(err, ErrCircuitOpen) || errors.Is(err, ErrProcessLimit) {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	sem := i.semaphore()
	if sem != nil {
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: rawTool, Arguments: args})
	if err != nil {
		var werr *jsonrpc.Error
		if errors.As(err, &werr) {
			i.recordSuccess()
			settled = true
			return nil, &UpstreamRPCError{Code: werr.Code, Message: werr.Message}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		reason := "transport_error"
		if errors.Is(err, transport.ErrProtocol) || errors.Is(err, ErrProtocol) {
			reason = "protocol_error"
		}
		i.recordInfraFailure(err, reason)
		settled = true
		// Connection likely broken: detach and close the session (outside lock).
		i.mu.Lock()
		var old *mcp.ClientSession
		var oldSlot uint64
		if !i.stopping && i.session == session {
			old = i.session
			oldSlot = i.procSlot
			i.session = nil
			i.client = nil
			i.stale = true
			i.gen++
			i.setStateLocked(StateUninitialized)
		}
		i.mu.Unlock()
		if old != nil {
			go func() {
				_ = old.Close()
				i.releaseSlotToken(oldSlot)
			}()
		}
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	i.recordSuccess()
	settled = true
	return res, nil
}

// UpstreamRPCError represents a JSON-RPC error response returned by an upstream.
type UpstreamRPCError struct {
	Code    int64
	Message string
}

func (e *UpstreamRPCError) Error() string { return fmt.Sprintf("upstream rpc error %d", e.Code) }

func sanitizeErr(err error) string {
	if err == nil {
		return ""
	}
	s := observability.SanitizeError(err.Error())
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

var _ = slog.Default
