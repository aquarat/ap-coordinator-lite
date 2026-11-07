// Package score computes ap-coordinator-lite's Wi-Fi experience scores.
//
// The criteria are deliberately simple, documented and explainable; see
// docs/experience-score.md for the rationale. Every component returns a
// 0-100 value and a human-readable reason, and the overall score is a blend
// of the worst component and the weighted mean, so one real problem (say,
// heavy retries) shows up instead of being averaged away.
package score

import (
	"fmt"
	"math"
	"sort"
)

// Component is one scored criterion.
type Component struct {
	Name   string  `json:"name"`
	Score  int     `json:"score"`  // 0-100
	Weight float64 `json:"weight"` // 0 means "not applicable this interval"
	Reason string  `json:"reason"`
}

// Result is a score with its explanation.
type Result struct {
	Score      int         `json:"score"` // 0-100, -1 when nothing was applicable
	Components []Component `json:"components"`
}

// Worst returns the lowest-scoring applicable component, for one-line
// summaries.
func (r Result) Worst() *Component {
	var w *Component
	for i := range r.Components {
		c := &r.Components[i]
		if c.Weight == 0 {
			continue
		}
		if w == nil || c.Score < w.Score {
			w = c
		}
	}
	return w
}

// ClientInput is what one interval (between two samples, normally 60 s)
// tells us about a station.
type ClientInput struct {
	Band     string // "ng" (2.4 GHz), "na" (5 GHz), "6e" (6 GHz)
	Signal   int    // dBm, e.g. -55
	Noise    int    // dBm noise floor, e.g. -95; 0 = unknown
	TxRateKb int    // AP->client PHY rate, kbps
	RxRateKb int    // client->AP PHY rate, kbps

	// Deltas over the interval. A negative or absent delta (counter reset
	// after re-association, first sample) should be passed as -1.
	IntervalSec   float64
	TxBytes       int64 // AP->client bytes
	RxBytes       int64
	TxAttempts    int64 // wifi_tx_attempts delta (MPDU attempts incl. retries)
	TxRetries     int64 // tx_retries delta
	TxDropped     int64 // wifi_tx_dropped delta
	ChannelBusy   int   // radio cu_total, %
	ChannelInterf int   // radio cu_interf, % (airtime used by other networks/noise)

	// Connection problems attributed to this client in the scoring window.
	AuthFailures int // event "failure" (WPA handshake / SAE)
	DNSTimeouts  int // event "dns timeout"
	DHCPFailures int // DHCP timeouts / no lease
}

// lerp maps x through the piecewise-linear curve given by points (x, y),
// with xs ascending; values outside are clamped to the end points.
func lerp(x float64, pts ...[2]float64) float64 {
	if x <= pts[0][0] {
		return pts[0][1]
	}
	for i := 1; i < len(pts); i++ {
		if x <= pts[i][0] {
			a, b := pts[i-1], pts[i]
			return a[1] + (b[1]-a[1])*(x-a[0])/(b[0]-a[0])
		}
	}
	return pts[len(pts)-1][1]
}

func clamp(v float64) int {
	return int(math.Round(math.Max(0, math.Min(100, v))))
}

// Client scores one station over one interval.
func Client(in ClientInput) Result {
	var cs []Component

	// 1. Link margin. SNR is what the radio actually decodes against; fall
	// back to raw signal when the noise floor is unknown. 25 dB SNR supports
	// the high MCS rates; under ~10 dB a link is barely usable.
	if in.Signal != 0 {
		if in.Noise < 0 && in.Noise > -120 {
			snr := float64(in.Signal - in.Noise)
			s := lerp(snr, [2]float64{8, 0}, [2]float64{15, 40}, [2]float64{25, 80}, [2]float64{35, 100})
			cs = append(cs, Component{"signal", clamp(s), 1, fmt.Sprintf("SNR %d dB (signal %d dBm, noise %d dBm)", in.Signal-in.Noise, in.Signal, in.Noise)})
		} else {
			s := lerp(float64(in.Signal), [2]float64{-88, 0}, [2]float64{-80, 30}, [2]float64{-72, 70}, [2]float64{-60, 100})
			cs = append(cs, Component{"signal", clamp(s), 1, fmt.Sprintf("signal %d dBm", in.Signal)})
		}
	}

	// Activity: how much the client actually used the link this interval.
	// Rate and retry problems matter in proportion to use; an idle sensor
	// on a slow link is not having a bad time.
	active := 0.0
	if in.IntervalSec > 0 && in.TxBytes >= 0 && in.RxBytes >= 0 {
		bps := float64(in.TxBytes+in.RxBytes) * 8 / in.IntervalSec
		active = math.Min(1, bps/1e6) // full weight from 1 Mbit/s average
	}

	// 2. PHY rate. Judged against what's useful on this house's 500 Mbit/s
	// connection, on a log scale, using the slower direction.
	rate := in.TxRateKb
	if in.RxRateKb > 0 && (rate == 0 || in.RxRateKb < rate) {
		rate = in.RxRateKb
	}
	if rate > 0 {
		mbps := float64(rate) / 1000
		s := lerp(math.Log10(mbps), [2]float64{math.Log10(6), 0}, [2]float64{math.Log10(24), 30},
			[2]float64{math.Log10(100), 65}, [2]float64{math.Log10(300), 90}, [2]float64{math.Log10(600), 100})
		// An idle client's "last rate" is often a 1-6 Mbit/s management
		// frame rate, so the rate only counts fully when there is traffic.
		w := 0.1 + 0.9*active
		cs = append(cs, Component{"rate", clamp(s), w, fmt.Sprintf("PHY rate %.0f Mbit/s (slower direction)", mbps)})
	}

	// 3. Retries: fraction of transmit attempts that were retries. Needs a
	// meaningful packet count to say anything.
	if in.TxAttempts >= 200 && in.TxRetries >= 0 {
		r := float64(in.TxRetries) / float64(in.TxAttempts) * 100
		s := lerp(r, [2]float64{5, 100}, [2]float64{15, 70}, [2]float64{30, 30}, [2]float64{50, 0})
		cs = append(cs, Component{"retries", clamp(s), 0.5 + 0.5*active, fmt.Sprintf("%.1f%% of %d transmissions retried", r, in.TxAttempts)})
	}

	// 4. Drops: frames given up on after all retries. Any meaningful rate of
	// these is felt as stalls.
	if in.TxAttempts >= 200 && in.TxDropped >= 0 {
		d := float64(in.TxDropped) / float64(in.TxAttempts) * 100
		s := lerp(d, [2]float64{0.1, 100}, [2]float64{1, 70}, [2]float64{5, 20}, [2]float64{10, 0})
		cs = append(cs, Component{"drops", clamp(s), 0.5 + 0.5*active, fmt.Sprintf("%.2f%% of transmissions dropped", d)})
	}

	// 5. Airtime: a busy channel means waiting to transmit. Only other
	// people's airtime and the total matter, not the client's own use.
	if in.ChannelBusy > 0 {
		busy := float64(in.ChannelBusy)
		s := lerp(busy, [2]float64{30, 100}, [2]float64{50, 75}, [2]float64{70, 40}, [2]float64{90, 0})
		reason := fmt.Sprintf("channel %d%% busy", in.ChannelBusy)
		if in.ChannelInterf > 0 {
			reason += fmt.Sprintf(" (%d%% from other networks/noise)", in.ChannelInterf)
		}
		cs = append(cs, Component{"airtime", clamp(s), 0.5, reason})
	}

	// 6. Connection problems seen as events. Each one is a user-visible
	// failure (couldn't join, name lookups timing out).
	if n := in.AuthFailures + in.DNSTimeouts + in.DHCPFailures; n > 0 {
		s := lerp(float64(n), [2]float64{0, 100}, [2]float64{1, 70}, [2]float64{3, 40}, [2]float64{10, 0})
		cs = append(cs, Component{"connectivity", clamp(s), 1,
			fmt.Sprintf("%d auth failures, %d DNS timeouts, %d DHCP failures", in.AuthFailures, in.DNSTimeouts, in.DHCPFailures)})
	} else {
		cs = append(cs, Component{"connectivity", 100, 0.25, "no failures"})
	}

	return combine(cs)
}

// combine blends the weighted mean with the worst applicable component, so a
// single bad criterion pulls the score down without zeroing it. A component's
// pull on the "worst" term is scaled by its weight (capped at 1): a
// low-confidence criterion can't single-handedly sink the score.
func combine(cs []Component) Result {
	var sum, wsum float64
	worst := 100.0
	for _, c := range cs {
		if c.Weight == 0 {
			continue
		}
		sum += float64(c.Score) * c.Weight
		wsum += c.Weight
		eff := 100 - (100-float64(c.Score))*math.Min(c.Weight, 1)
		if eff < worst {
			worst = eff
		}
	}
	if wsum == 0 {
		return Result{Score: -1, Components: cs}
	}
	mean := sum / wsum
	return Result{Score: clamp(0.5*mean + 0.5*worst), Components: cs}
}

// Aggregate scores a group (an AP, a radio, the site) from its clients'
// scores, weighting by traffic so busy clients count more, with a floor so
// idle clients still count a little.
func Aggregate(scores []int, bytes []int64) int {
	var sum, wsum float64
	for i, s := range scores {
		if s < 0 {
			continue
		}
		w := 1.0
		if i < len(bytes) && bytes[i] > 0 {
			w += math.Log10(float64(bytes[i]))
		}
		sum += float64(s) * w
		wsum += w
	}
	if wsum == 0 {
		return -1
	}
	return clamp(sum / wsum)
}

// Percentile returns the p-th percentile (0-100) of the applicable scores,
// e.g. the 10th percentile is "how bad is it for the worst-off clients".
func Percentile(scores []int, p float64) int {
	var v []int
	for _, s := range scores {
		if s >= 0 {
			v = append(v, s)
		}
	}
	if len(v) == 0 {
		return -1
	}
	sort.Ints(v)
	i := int(math.Round(p / 100 * float64(len(v)-1)))
	return v[i]
}
