# RF: channel use, spectrum surveys, neighbours, quick scans

Added 2026-11-05. UI: **RF** (`/rf`) and `/rf/neighbors`.
Protocol details: `docs/protocol.md` §13. Verified on U7 Pro Max, firmware 8.7.11.19419.

## What is shown and where it comes from

| Section | Source | Cost to Wi-Fi |
|---|---|---|
| Your channels: avg / p95 / peak busy, ours vs others, hour-of-day profile, hourly trend | `radio_table[].athstats` (`cu_total`, `cu_self_tx/rx`, `cu_interf`) of the operating channel, sampled per minute into `radio_samples` (total ≈ ours + others) | none (the AP measures it anyway) |
| Spectrum survey: % busy and interference per channel, per band and scan width | `radio_table[].spectrum_table` and `spectrum_table_time` (**the table's age in seconds**), stored once per scan in `spectrum_channels` (90 days) | none to read; refreshed only by a scan |
| Neighbouring networks | `radio_table[].scan_table` (serving radios) and `scan_radio_table[].scan_table` (the dedicated scan radio `wifi3`), upserted per minute into `neighbors` (30 days); our own BSSIDs flagged and hidden by default | none |

## Quick scans (on demand)

- Buttons per AP on the RF page (2.4, 5, 6 GHz, or all bands in the order 5 → 2.4 → 6, like the
  old controller's nightly job). Managed APs only (same safety catch as config pushes).
- ap-coordinator-lite replies to the AP's next full inform with
  `{"_type":"cmd","cmd":"quick-scan","scan-band":0|1|2,"scan-bw":<the radio's current width>}`.
  One band at a time; queued bands follow on later informs.
- Done = the AP reported `quickscan_scanning:true` and then an inform without it, or that band's
  table became younger than the time since delivery; timeout 2 minutes. Per-channel
  `EVT_AP_QuickScanEvent` notifications are shown as live progress and are not stored as events.
  Each finished scan is an event (type `rf scan`, with duration and result) and an audit entry.
- **Impact:** the scan runs on the band's **client-serving radio** (wifi0/1/2) through an existing
  client VAP; the dedicated scan radio is not used (AP script `ath_quick_airtime_scan` skips it).
  Clients stay associated, but the radio leaves its channel briefly. The UniFi controller ran it
  every night at 03:00. Duration from its logs: 5 GHz within 12–16 s, 2.4 GHz within 27–31 s.
  **Latency impact not measured yet** (e.g. for game streaming or video calls).
- Not implemented: `spectrum-scan` (the "full" scan). It replaces every WLAN with a temporary
  open `vport-*` VAP and takes the AP offline for minutes.
- **Routine scans**: an on/off switch and an interval (3, 6, 12 or
  24 hours) on the RF page, **off by default** because the latency impact is unmeasured. Runs line up with
  03:00 local time (24 h = 03:00; 12 h = 03:00 and 15:00; 6 h = 03, 09, 15, 21; 3 h = every third
  hour from 00:00) and queue all bands on every managed AP that isn't already scanning. Stored as
  setting `_rf_scan_schedule`; enabling waits for the next slot. The binary embeds Go's
  tzdata; set `TZ` (e.g. `TZ=Europe/London`) so slots and the hour-of-day profile follow
  local time.

## API

`/api/v1/devices/{mac}/samples` has the per-minute radio samples. Spectrum and neighbour
endpoints are not in the API yet.
