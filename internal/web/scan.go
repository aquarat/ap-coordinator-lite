package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aquarat/ap-coordinator-lite/internal/controller"
	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

// On-demand quick scans (controller/scan.go, docs/rf.md).

type scanView struct {
	MAC, Name string
	Managed   bool
	Status    controller.ScanStatus
	Busy      bool
}

// addScanState adds each AP's scan state to the RF page, and asks the page
// to refresh itself while a scan is queued or running.
func (s *Server) addScanState(r *http.Request, data map[string]any) {
	aps, _ := s.aps(r.Context())
	var views []scanView
	busy := false
	for _, a := range aps {
		v := scanView{MAC: a.MAC, Name: a.Name, Managed: a.Mode == store.ModeManaged && s.ctl.ManagedAllowed(),
			Status: s.ctl.ScanStatusOf(a.MAC)}
		v.Busy = len(v.Status.Queue) > 0 || (v.Status.Current != nil && v.Status.Current.Result == "")
		busy = busy || v.Busy
		views = append(views, v)
	}
	data["Scans"] = views
	data["ScanAvailable"] = true
	sc := s.ctl.ScanScheduleGet(r.Context())
	data["Schedule"] = sc
	data["ScheduleIntervals"] = controller.ScanIntervals
	if sc.Enabled {
		data["NextScan"] = controller.NextScanSlot(time.Unix(sc.LastRun, 0).In(time.Local), sc.EveryHours)
	}
	if busy {
		data["Refresh"] = 5
	}
}

func (s *Server) rfSchedule(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	on := r.FormValue("enabled") == "on"
	every, _ := strconv.Atoi(r.FormValue("every"))
	if err := s.ctl.ScanScheduleSet(ctx, on, every); err != nil {
		s.fail(w, r, 500, err)
		return
	}
	sc := s.ctl.ScanScheduleGet(ctx)
	s.st.Audit(ctx, userOf(r), "rf scan schedule", fmt.Sprintf("enabled=%v every=%dh", sc.Enabled, sc.EveryHours))
	http.Redirect(w, r, "/rf#scan", http.StatusSeeOther)
}

func (s *Server) rfScan(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	mac := strings.ToLower(r.FormValue("mac"))
	d, err := s.st.Device(ctx, mac)
	if err != nil || d == nil {
		s.fail(w, r, 404, fmt.Errorf("no such AP"))
		return
	}
	var bands []string
	switch b := r.FormValue("band"); b {
	case "ng", "na", "6e":
		bands = []string{b}
	case "all":
		bands = []string{"na", "ng", "6e"} // the old controller's nightly order
	default:
		s.fail(w, r, 400, fmt.Errorf("unknown band"))
		return
	}
	// Scan at each radio's current width, as the old controller's UI does.
	widths := map[string]int{}
	for _, rv := range s.apView(d).Radios {
		widths[rv.Band] = rv.BW
	}
	if err := s.ctl.RequestQuickScan(ctx, mac, bands, widths, userOf(r)); err != nil {
		s.fail(w, r, 409, err)
		return
	}
	http.Redirect(w, r, "/rf#scan", http.StatusSeeOther)
}
