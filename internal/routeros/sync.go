package routeros

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

// Status of the lease mirror, for the UI and the API.
type Status struct {
	Configured  bool      `json:"configured"`
	Addr        string    `json:"addr,omitempty"`
	User        string    `json:"user,omitempty"`
	LastOK      time.Time `json:"last_ok"`
	LastError   string    `json:"last_error,omitempty"`
	LastErrorAt time.Time `json:"last_error_at"`
	Leases      int       `json:"leases"`
}

// Syncer mirrors the router's DHCP leases into the store.
type Syncer struct {
	cfg Config
	st  *store.Store
	log *slog.Logger

	mu     sync.Mutex
	status Status
}

func NewSyncer(cfg Config, st *store.Store, log *slog.Logger) *Syncer {
	return &Syncer{cfg: cfg, st: st, log: log, status: Status{Configured: cfg.Addr != "" && cfg.User != "", Addr: cfg.Addr, User: cfg.User}}
}

func (s *Syncer) Status() Status {
	if s == nil {
		return Status{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// SyncOnce fetches and stores the leases.
func (s *Syncer) SyncOnce(ctx context.Context) error {
	ls, err := FetchLeases(ctx, s.cfg)
	if err == nil {
		rows := make([]store.RouterLease, 0, len(ls))
		for _, l := range ls {
			rows = append(rows, store.RouterLease{MAC: l.MAC, Address: l.Address, HostName: l.HostName, Comment: l.Comment, Status: l.Status, Dynamic: l.Dynamic})
		}
		err = s.st.ReplaceRouterLeases(ctx, rows)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.status.LastError, s.status.LastErrorAt = err.Error(), time.Now()
		return err
	}
	s.status.LastOK, s.status.Leases, s.status.LastError = time.Now(), len(ls), ""
	return nil
}

// Run syncs now and then every interval until ctx ends. Failures are
// logged once per distinct error.
func (s *Syncer) Run(ctx context.Context, every time.Duration) {
	var last string
	for {
		err := s.SyncOnce(ctx)
		switch {
		case err != nil && err.Error() != last:
			s.log.Warn("router lease sync", "addr", s.cfg.Addr, "err", err)
			last = err.Error()
		case err == nil && last != "":
			s.log.Info("router lease sync recovered", "addr", s.cfg.Addr)
			last = ""
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}
