package web

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/aquarat/ap-coordinator-lite/internal/store"
)

// Channel and width choices per band for the UK (country 826). The firmware
// enforces regulatory limits itself; these lists just keep the UI sensible.
var (
	channelsNG = []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}
	channelsNA = []int{36, 40, 44, 48, 52, 56, 60, 64, 100, 104, 108, 112, 116, 120, 124, 128, 132, 136, 140, 144, 149, 153, 157, 161, 165}
	channels6E = func() []int {
		var out []int
		for c := 1; c <= 93; c += 4 { // UK: lower 6 GHz band (5925-6425 MHz)
			out = append(out, c)
		}
		return out
	}()
	widths     = map[string][]int{"ng": {20, 40}, "na": {20, 40, 80, 160}, "6e": {20, 40, 80, 160, 320}}
	powerModes = []string{"auto", "high", "medium", "low", "custom"}
)

func channelsFor(band string) []int {
	switch band {
	case "ng":
		return channelsNG
	case "na":
		return channelsNA
	case "6e":
		return channels6E
	}
	return nil
}

// RadioSetting is one radio_table entry as the settings form sees it.
type RadioSetting struct {
	Name, Band       string
	Channel          string // "auto" or a number
	HT               int
	TxPowerMode      string
	TxPower          int
	MinTx, MaxTx     int
	Channels, Widths []int
	PowerModes       []string
}

func radioSettings(d *store.Device) []RadioSetting {
	var out []RadioSetting
	for _, r := range d.Doc.Docs("radio_table") {
		band := r.String("radio")
		ch := "auto"
		if v, ok := r["channel"]; ok {
			ch = strings.TrimSuffix(fmt.Sprint(v), ".0") // JSON numbers decode as float64
			if f, ok := v.(float64); ok {
				ch = strconv.Itoa(int(f))
			}
		}
		out = append(out, RadioSetting{
			Name: r.String("name"), Band: band, Channel: ch, HT: r.Int("ht", 20),
			TxPowerMode: r.String("tx_power_mode"), TxPower: r.Int("tx_power", 0),
			MinTx: r.Int("min_txpower", 0), MaxTx: r.Int("max_txpower", 0),
			Channels: channelsFor(band), Widths: widths[band], PowerModes: powerModes,
		})
	}
	return out
}

// deviceSettings saves name, LED and per-radio settings into the device
// document (UniFi field names). Takes effect only in managed mode.
func (s *Server) deviceSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d, err := s.st.Device(ctx, r.PathValue("mac"))
	if err != nil || d == nil {
		s.fail(w, r, 404, fmt.Errorf("no such device"))
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, 400, err)
		return
	}
	if n := strings.TrimSpace(r.FormValue("name")); n != "" {
		if len(n) > 64 {
			s.fail(w, r, 400, fmt.Errorf("name too long"))
			return
		}
		d.Name = n
		d.Doc["name"] = n
	}
	switch led := r.FormValue("led_override"); led {
	case "on", "off", "default":
		d.Doc["led_override"] = led
	case "":
	default:
		s.fail(w, r, 400, fmt.Errorf("bad LED setting"))
		return
	}
	var changes []string
	for _, rad := range d.Doc.Docs("radio_table") {
		name, band := rad.String("name"), rad.String("radio")
		if ch := r.FormValue(name + ".channel"); ch != "" {
			if ch == "auto" {
				rad["channel"] = "auto"
			} else {
				n, err := strconv.Atoi(ch)
				if err != nil || !slices.Contains(channelsFor(band), n) {
					s.fail(w, r, 400, fmt.Errorf("%s: channel %q not allowed on %s", name, ch, bandName(band)))
					return
				}
				rad["channel"] = n
			}
		}
		if ht := r.FormValue(name + ".ht"); ht != "" {
			n, err := strconv.Atoi(ht)
			if err != nil || !slices.Contains(widths[band], n) {
				s.fail(w, r, 400, fmt.Errorf("%s: width %q not allowed on %s", name, ht, bandName(band)))
				return
			}
			rad["ht"] = n
		}
		if pm := r.FormValue(name + ".tx_power_mode"); pm != "" {
			if !slices.Contains(powerModes, pm) {
				s.fail(w, r, 400, fmt.Errorf("%s: bad power mode", name))
				return
			}
			rad["tx_power_mode"] = pm
			if pm == "custom" {
				p, err := strconv.Atoi(r.FormValue(name + ".tx_power"))
				lo, hi := rad.Int("min_txpower", 1), rad.Int("max_txpower", 30)
				if err != nil || p < lo || p > hi {
					s.fail(w, r, 400, fmt.Errorf("%s: power must be %d-%d dBm", name, lo, hi))
					return
				}
				rad["tx_power"] = p
			}
		}
		changes = append(changes, fmt.Sprintf("%s ch=%v ht=%v power=%v", name, rad["channel"], rad["ht"], rad["tx_power_mode"]))
	}
	if err := s.st.PutDevice(ctx, d); err != nil {
		s.fail(w, r, 500, err)
		return
	}
	s.st.Audit(ctx, userOf(r), "device settings", d.MAC+" "+strings.Join(changes, "; "))
	http.Redirect(w, r, "/devices/"+d.MAC, http.StatusSeeOther)
}
