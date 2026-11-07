package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/controller"
)

func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	s.renderSettings(w, r, "", "")
}

func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, newKey, newKeyName string) {
	ctx := r.Context()
	keys, err := s.st.APIKeys(ctx)
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	audit, _ := s.st.AuditLog(ctx, 50)
	data := map[string]any{"Keys": keys, "NewKey": newKey, "NewKeyName": newKeyName, "Audit": audit, "APIOnLAN": s.opts.APIOnLAN}
	if s.opts.RouterStatus != nil {
		data["Router"] = s.opts.RouterStatus()
	}
	if s.opts.SyslogStats != nil {
		data["Syslog"] = s.opts.SyslogStats()
		data["SyslogRetention"] = s.opts.SyslogRetention
	}
	data["MemWatch"] = s.ctl.MemWatchGet(ctx)
	data["MemModes"] = controller.MemWatchModes
	data["MemStatus"], _ = s.ctl.MemStatus(ctx, time.Now())
	s.render(w, r, "settings", data)
}

// memWatch saves the AP memory watchdog settings (controller/memwatch.go).
func (s *Server) memWatch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	warn, err1 := strconv.ParseFloat(r.FormValue("warn_pct"), 64)
	reboot, err2 := strconv.ParseFloat(r.FormValue("reboot_pct"), 64)
	if err1 != nil || err2 != nil {
		s.fail(w, r, 400, fmt.Errorf("levels must be numbers"))
		return
	}
	m := controller.MemWatch{Mode: r.FormValue("mode"), WarnPct: warn, RebootPct: reboot}
	if err := s.ctl.MemWatchSet(ctx, m); err != nil {
		s.fail(w, r, 400, err)
		return
	}
	s.st.Audit(ctx, userOf(r), "memory watchdog", fmt.Sprintf("mode=%s warn=%.0f%% reboot=%.0f%%", m.Mode, m.WarnPct, m.RebootPct))
	http.Redirect(w, r, "/settings#memory", http.StatusSeeOther)
}

func (s *Server) createAPIKey(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" || len(name) > 64 {
		s.fail(w, r, 400, fmt.Errorf("give the key a name (up to 64 characters), e.g. who or what uses it"))
		return
	}
	key, err := s.st.CreateAPIKey(r.Context(), name, userOf(r))
	if err != nil {
		s.fail(w, r, 500, err)
		return
	}
	s.st.Audit(r.Context(), userOf(r), "api key created", name)
	w.Header().Set("Cache-Control", "no-store")
	s.renderSettings(w, r, key, name)
}

func (s *Server) revokeAPIKey(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, 400, err)
		return
	}
	if err := s.st.RevokeAPIKey(r.Context(), id); err != nil {
		s.fail(w, r, 500, err)
		return
	}
	s.st.Audit(r.Context(), userOf(r), "api key revoked", strconv.FormatInt(id, 10))
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}
