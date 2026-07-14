package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type authStats struct {
	SuccessCount    int64     `json:"success_count"`
	FailCount       int64     `json:"fail_count"`
	TokenTotal      int64     `json:"token_total"`
	BannedUntil     time.Time `json:"banned_until,omitempty"`
	BanReason       banReason `json:"ban_reason,omitempty"`
	LastSuccessAt   time.Time `json:"last_success_at,omitempty"`
	LastFailAt      time.Time `json:"last_fail_at,omitempty"`
	LastFailSnippet string    `json:"last_fail_snippet,omitempty"`
}

type sessionBinding struct {
	AuthID    string    `json:"auth_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

type routerState struct {
	mu       sync.Mutex
	auths    map[string]*authStats
	sessions map[string]sessionBinding
	// rrCursors: key = provider|model|bucket → next index
	rrCursors map[string]int
	// persistLoaded marks that disk state was applied once this process.
	persistLoaded bool
	// lastPersistAt throttles disk writes under high QPS.
	lastPersistAt time.Time
}

type persistedState struct {
	Version  int                       `json:"version"`
	SavedAt  time.Time                 `json:"saved_at"`
	Auths    map[string]*authStats     `json:"auths"`
	Sessions map[string]sessionBinding `json:"sessions,omitempty"`
}

var globalState = newRouterState()

func newRouterState() *routerState {
	return &routerState{
		auths:     make(map[string]*authStats),
		sessions:  make(map[string]sessionBinding),
		rrCursors: make(map[string]int),
	}
}

func (s *routerState) ensureAuth(id string) *authStats {
	st, ok := s.auths[id]
	if !ok {
		st = &authStats{}
		s.auths[id] = st
	}
	return st
}

func (s *routerState) nextRR(cursorKey string, n int) int {
	if n <= 0 {
		return 0
	}
	cur := s.rrCursors[cursorKey]
	if cur < 0 {
		cur = 0
	}
	idx := cur % n
	s.rrCursors[cursorKey] = cur + 1
	return idx
}

func (s *routerState) loadFromDisk(path string) error {
	path = filepath.Clean(path)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var ps persistedState
	if err := json.Unmarshal(data, &ps); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ps.Auths != nil {
		s.auths = ps.Auths
	}
	if ps.Sessions != nil {
		s.sessions = ps.Sessions
	}
	return nil
}

func (s *routerState) saveToDisk(path string) error {
	path = filepath.Clean(path)
	s.mu.Lock()
	ps := persistedState{
		Version:  1,
		SavedAt:  time.Now().UTC(),
		Auths:    make(map[string]*authStats, len(s.auths)),
		Sessions: make(map[string]sessionBinding, len(s.sessions)),
	}
	for k, v := range s.auths {
		cp := *v
		ps.Auths[k] = &cp
	}
	for k, v := range s.sessions {
		ps.Sessions[k] = v
	}
	s.mu.Unlock()

	data, err := json.MarshalIndent(ps, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

const persistMinInterval = 10 * time.Second

func maybePersist(cfg pluginConfig) {
	if !cfg.PersistState {
		return
	}
	globalState.mu.Lock()
	if !globalState.lastPersistAt.IsZero() && time.Since(globalState.lastPersistAt) < persistMinInterval {
		globalState.mu.Unlock()
		return
	}
	globalState.lastPersistAt = time.Now()
	globalState.mu.Unlock()

	if err := globalState.saveToDisk(cfg.StatePath); err != nil {
		logWarn("persist state failed: %v", err)
	}
}

// maybeLoadPersist loads disk state at most once per process while persist is enabled.
// Reconfigure must not reload and clobber fresher in-memory bans.
func maybeLoadPersist(cfg pluginConfig) {
	if !cfg.PersistState {
		return
	}
	globalState.mu.Lock()
	if globalState.persistLoaded {
		globalState.mu.Unlock()
		return
	}
	globalState.persistLoaded = true
	globalState.mu.Unlock()

	if err := globalState.loadFromDisk(cfg.StatePath); err != nil {
		logWarn("load state failed: %v", err)
	}
}

// forcePersist writes immediately (shutdown path).
func forcePersist(cfg pluginConfig) {
	if !cfg.PersistState {
		return
	}
	if err := globalState.saveToDisk(cfg.StatePath); err != nil {
		logWarn("persist state failed: %v", err)
	}
}
