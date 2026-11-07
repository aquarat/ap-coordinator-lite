# Wi-Fi experience score

ap-coordinator-lite computes its own 0-100 score per client, per AP and for the whole site. The UniFi
controller's "experience" numbers come from an undocumented per-station `satisfaction` the AP
firmware calculates; we show that next to ours for comparison but don't use it.

Code: `internal/score/score.go`. Inputs are taken once a minute from each AP's stats inform,
plus the event notifications the APs push in real time.

## Principles

1. **Explainable.** Every score comes with the components behind it and the measured value
   that cost points ("12.3% of 8,000 transmissions retried"). The client page shows the
   table.
2. **Problems you'd feel, not theoretical capability.** A smart plug on 2.4 GHz at 72 Mbit/s
   that sends a few kilobytes a minute isn't having a bad time. Rate, retry and drop
   criteria are weighted by how much the client actually used the link in the interval.
3. **One real problem should show.** The final score blends the weighted mean of the
   components with the worst component, so heavy retries or repeated DNS timeouts pull the
   score down instead of being averaged away. A component's pull on the "worst" term is
   scaled by its weight, so a low-confidence criterion can't sink the score on its own.

## Components (per client, per one-minute interval)

| Component | Measures | 100 at | 0 at | Weight |
|---|---|---|---|---|
| signal | SNR (signal minus the radio's noise floor); raw signal if the noise is unknown | ≥ 35 dB SNR (or ≥ -60 dBm) | ≤ 8 dB SNR (or ≤ -88 dBm) | 1 |
| rate | Slower of the AP→client and client→AP PHY rates, log scale, judged against a typical 500 Mbit/s internet link | ≥ 600 Mbit/s (300 → 90, 100 → 65, 24 → 30) | ≤ 6 Mbit/s | 0.1 idle … 1 at ≥ 1 Mbit/s average traffic |
| retries | Retried share of transmit attempts (needs ≥ 200 attempts) | ≤ 5% | ≥ 50% | 0.5 idle … 1 active |
| drops | Frames dropped after all retries, share of attempts | ≤ 0.1% | ≥ 10% | 0.5 idle … 1 active |
| airtime | How busy the client's channel is (`cu_total`), noting how much is other networks/noise (`cu_interf`) | ≤ 30% | ≥ 90% | 0.5 |
| connectivity | WPA/SAE auth failures, DNS timeouts and DHCP failures attributed to the client in the last 15 minutes | none | ≥ 10 | 1 (0.25 when there are none) |

Curves are piecewise linear between the listed points (see the code for every point).

**Combination:** `score = 0.5 × weighted_mean + 0.5 × worst`, where
`worst = min over components of 100 − (100 − score) × min(weight, 1)`.

**Activity:** `active = min(1, (tx_bytes + rx_bytes) × 8 / interval / 1 Mbit/s)`, using
counter deltas between samples. On a client's first sample (no deltas yet) it counts as idle.

## Aggregates

- **AP score:** client scores weighted by `1 + log10(bytes moved in the interval)`, so busy
  clients count more but idle ones still count.
- **Site score:** the mean of current client scores, shown with the **worst-10% score**
  (10th percentile), which answers "how bad is it for the worst-off devices".

## Known limitations and ideas

- No latency measurement yet. The APs report `wifi_tx_latency_mov` and TCP latency stats
  (`tx_tcp_stats.lat_avg`), but on firmware 8.7.11 the TCP ones were -1 (disabled). Worth
  adding once we know what turns them on.
- Roaming quality (sticky clients at weak signal while the other AP is strong) isn't scored
  yet. `sta_roam` events and per-AP signal would allow it.
- The thresholds are a first attempt (2026-11-05). Tune them against what users actually
  experience and record changes in `docs/notes.md`.
