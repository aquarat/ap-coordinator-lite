# AP memory and the memory watchdog

Added 2026-11-05. Code: `internal/controller/memwatch.go`. UI: Settings → AP memory
watchdog, the memory chart on each AP's page, and a "memory NN%" tag on the overview. API:
`GET /api/v1/memory`.

## Why: a kernel memory leak (firmware 8.7.11.19419, U7 Pro Max)

Observed on one of two U7 Pro Max APs on firmware 8.7.11:

- After 26 days up: MemAvailable **58 MB** of 779 MB (memory ~93%), SUnreclaim
  (unreclaimable kernel slab) **437 MB**. The other AP, 65 days up: MemAvailable 185 MB,
  SUnreclaim 259 MB.
- A reboot gave MemAvailable 340 MB and SUnreclaim 226 MB. So about 211 MB of kernel memory
  had built up in 26 days, roughly **8 MB/day**. The other AP grew far more slowly.
- The memory is kernel memory, not a process: the largest process used about 64 MB. The
  likely source is the Wi-Fi driver.
- **The leaking cache can't be named.** This firmware has no `/proc/slabinfo` at all (checked
  as uid 0).
- **Prime suspect: client connect/disconnect churn.** On the leaking AP, a neighbour's IoT
  device retried authentication on a hidden WLAN every few seconds (syslog showed `node …
  logically deleted` for each attempt), and a battery-powered ESPHome device reconnected
  about once a minute. The retry loop stopped when that hidden WLAN was removed.
- **Weaker leads:** a per-AP lock-to-AP MAC ACL, and repeated MLO join failures.
- **How to tell:** watch "Growth since boot" in the watchdog table (Settings). Near zero after
  the warm-up hour means the cause is gone; about +1 %/day means it isn't.

If you run these APs, the growth estimate on your own site is useful data: please add it to an
issue.

`system-stats.mem` in the inform is (total − available) / total, as a percentage: 59.6% matched
MemAvailable 322 MB of 779 MB. It is the value sampled each minute into `ap_samples.mem`.

## The watchdog

Runs once a minute.

| Mode | What it does |
|---|---|
| Off | Nothing, apart from restart detection. |
| **Warn only** (default) | "memory high" event when an AP has been ≥ the warning level (default **85%**) for a full hour; "memory normal" when it drops 2 points below; red tag on the overview and AP page. |
| Warn and reboot | Also reboots an AP that has been ≥ the reboot level (default **90%**) for a full hour. |

- **"For a full hour"** means at least 45 samples in the last 60 minutes, all of them at or
  above the level. Gaps in the data never count as high.
- **Reboot guardrails**, all of which must hold (the Settings table shows which one blocks a
  reboot right now):
  - the AP is managed and `-allow-managed` is on;
  - it is between **03:30 and 05:00** local time (set `TZ`);
  - every other AP is online and has been up for at least an hour, and there is at least
    one other AP;
  - the watchdog hasn't rebooted this AP in the last **3 days**, nor any AP in the last
    **20 hours**, so two APs are never rebooted the same night.
- **The reboot itself** is the controller's own reply, `{"_type":"reboot","reboot_type":"soft"}`
  (docs/protocol.md §3.4). It is sent once, on the AP's next stats inform (never on a
  notification). A queued reboot that hasn't been delivered within 10 minutes is dropped.
  - Each reboot is logged as an "ap reboot" event and in the audit log (user "memory
    watchdog").
  - The AP's `mcad` handles this message: its binary contains `[reboot] reboot` next to its
    `setdefault` and `fwupdate` handlers.
  - **The watchdog reboot has not been exercised on a real AP yet.** A manual reboot over SSH
    took 65 s from command to informing again.
- **Restarts:** whenever an AP's boot time moves forward (uptime went backwards), an "ap
  restarted" event is logged with the previous uptime and whether the watchdog asked for it.
  This works in every mode.
- **State** lives in settings `_mem_watchdog` (the configured mode and levels) and
  `_mem_watchdog_state` (per AP: `high_since`, `last_reboot`, `boot_ts`).

## Growth estimate

A least-squares line through memory % since the last boot, over up to 24 hours, leaving out
the first hour after boot (clients reconnecting cause a warm-up jump). It is shown only once
it spans 6 hours. MB/day uses `sys_stats.mem_total` from the last inform. "Reboot level in"
is (reboot level − now) / slope, shown only when the slope is above 0.05 %/day.
