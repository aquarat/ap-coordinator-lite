// Command ap-coordinator-lite is a minimal controller for Ubiquiti UniFi access points.
//
//	ap-coordinator-lite -db /data/ap-coordinator-lite.db [-import /path/to/mongo-export]
//	ap-coordinator-lite -demo    # simulated site, throwaway database, UI on :8081
//
// Configuration comes from flags or the matching environment variables
// (flag name upper-cased, dashes to underscores, prefixed APC_), e.g.
// APC_UPSTREAM, APC_PROXY_SECRET. See docs/deploy.md.
package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // distroless has no zoneinfo; TZ (e.g. Europe/London) needs it for local-time views and scan slots

	"github.com/aquarat/ap-coordinator-lite/internal/cfggen"
	"github.com/aquarat/ap-coordinator-lite/internal/controller"
	"github.com/aquarat/ap-coordinator-lite/internal/demo"
	"github.com/aquarat/ap-coordinator-lite/internal/importer"
	"github.com/aquarat/ap-coordinator-lite/internal/routeros"
	"github.com/aquarat/ap-coordinator-lite/internal/store"
	"github.com/aquarat/ap-coordinator-lite/internal/syslogd"
	"github.com/aquarat/ap-coordinator-lite/internal/web"
)

func main() {
	var (
		dbPath        = flag.String("db", "ap-coordinator-lite.db", "SQLite database path")
		importDir     = flag.String("import", "", "import a mongoexport directory from the old controller, then exit")
		informAddr    = flag.String("inform-listen", ":8080", "address for the device inform endpoint")
		webAddr       = flag.String("web-listen", ":8081", "address for the web UI (put it behind Traefik forward-auth)")
		upstream      = flag.String("upstream", "", "old controller inform URL for proxy mode, e.g. http://unifi_unifi-network-application:8080/inform")
		interval      = flag.Int("interval", 0, "inform interval (s) requested in our own noop replies; 0 leaves the AP's setting")
		captureDir    = flag.String("capture-dir", "", "directory to save non-noop replies from the upstream controller")
		allowManaged  = flag.Bool("allow-managed", false, "safety catch: allow pushing config to devices in managed mode")
		allowAdoption = flag.Bool("allow-adoption", false, "EXPERIMENTAL, untested: adopt default-key devices")
		secretHeader  = flag.String("proxy-secret-header", "X-AP-Coordinator-Proxy", "header the reverse proxy adds")
		proxySecret   = flag.String("proxy-secret", "", "required value of that header (empty disables the check: development only)")
		groups        = flag.String("allowed-groups", "admins", "comma-separated Remote-Groups allowed in the UI (empty: any authenticated user)")
		devUser       = flag.String("dev-user", "", "DEVELOPMENT ONLY: user to assume when no Remote-User header is present")
		retention     = flag.Duration("retention", 30*24*time.Hour, "keep samples this long")
		evRetention   = flag.Duration("event-retention", 90*24*time.Hour, "keep events this long")
		syslogAddr    = flag.String("syslog-listen", ":5514", "UDP address for the APs' remote syslog (empty: off)")
		syslogDB      = flag.String("syslog-db", "", "syslog database (default: syslog.db next to -db)")
		syslogKeep    = flag.Duration("syslog-retention", 14*24*time.Hour, "keep syslog lines this long")
		routerAddr    = flag.String("router-addr", "", "MikroTik RouterOS API address for DHCP lease names, e.g. 192.168.1.1:8728 (empty: off)")
		routerUser    = flag.String("router-user", "", "RouterOS user (read + api policies only; docs/router.md)")
		routerPass    = flag.String("router-password", "", "RouterOS password")
		routerTLS     = flag.Bool("router-tls", false, "use the API-SSL service (usually port 8729)")
		routerVerify  = flag.Bool("router-verify-tls", false, "verify the router's TLS certificate (RouterOS certificates are usually self-signed)")
		routerEvery   = flag.Duration("router-interval", 5*time.Minute, "lease sync interval")
		apiOnInform   = flag.Bool("api-on-inform-port", true, "also serve the read-only API (key auth) on the inform listener")
		lanAPIURL     = flag.String("api-lan-url", "", "how the LAN API is reached, e.g. http://192.168.1.10:8080/api/v1/ (shown in Settings)")
		logLevel      = flag.String("log-level", "info", "debug, info, warn, error")
		demoMode      = flag.Bool("demo", false, "run a simulated site (two fictional APs and clients) in a throwaway database; no inform, syslog or router connections")
		healthcheck   = flag.String("healthcheck", "", "GET this URL, exit 0 on 200 (container healthcheck; distroless has no curl)")
	)
	flag.VisitAll(func(f *flag.Flag) {
		env := "APC_" + strings.ToUpper(strings.ReplaceAll(f.Name, "-", "_"))
		if v, ok := os.LookupEnv(env); ok {
			flag.Set(f.Name, v)
		}
	})
	flag.Parse()

	if *healthcheck != "" {
		c := &http.Client{Timeout: 3 * time.Second}
		resp, err := c.Get(*healthcheck)
		if err != nil || resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		os.Exit(0)
	}

	if *demoMode {
		dir, err := os.MkdirTemp("", "apc-demo-")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer os.RemoveAll(dir)
		*dbPath = filepath.Join(dir, "demo.db")
		*informAddr, *syslogAddr, *routerAddr, *upstream, *importDir = "", "", "", "", ""
		*apiOnInform, *allowManaged, *allowAdoption = false, true, false
		*proxySecret = ""
		if *devUser == "" {
			*devUser = "demo"
		}
		*groups = ""
	}

	var lvl slog.Level
	lvl.UnmarshalText([]byte(*logLevel))
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))

	st, err := store.Open(*dbPath)
	if err != nil {
		log.Error("open db", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *importDir != "" {
		res, err := importer.FromDir(ctx, st, *importDir)
		if err != nil {
			log.Error("import", "err", err)
			os.Exit(1)
		}
		fmt.Printf("imported %d devices, %d WLANs, %d networks, %d settings, %d clients\n",
			res.Devices, res.WLANs, res.Networks, res.Settings, res.Clients)
		return
	}

	if *captureDir != "" {
		if err := os.MkdirAll(*captureDir, 0o700); err != nil {
			log.Error("capture dir", "err", err)
			os.Exit(1)
		}
	}

	gen := cfggen.New(st)
	ctl := controller.New(st, gen, controller.Options{
		Upstream: *upstream, Interval: *interval, CaptureDir: *captureDir,
		AllowManaged: *allowManaged, AllowAdoption: *allowAdoption,
	}, log)

	var allowed []string
	for _, g := range strings.Split(*groups, ",") {
		if g = strings.TrimSpace(g); g != "" {
			allowed = append(allowed, g)
		}
	}
	if *proxySecret == "" && !*demoMode {
		log.Warn("no proxy secret: the UI trusts Remote-User from anyone who can reach it (development only)")
	}
	opts := web.Options{
		ProxySecretHeader: *secretHeader, ProxySecret: *proxySecret, AllowedGroups: allowed, DevUser: *devUser,
		SyslogRetention: *syslogKeep,
	}

	var syslogSrv *syslogd.Server
	if *syslogAddr != "" {
		path := *syslogDB
		if path == "" {
			path = filepath.Join(filepath.Dir(*dbPath), "syslog.db")
		}
		ls, err := syslogd.OpenStore(path)
		if err != nil {
			log.Error("syslog db", "err", err)
			os.Exit(1)
		}
		defer ls.Close()
		syslogSrv = syslogd.New(ls, syslogDevices(st), log)
		opts.Syslog, opts.SyslogStats = ls, syslogSrv.Stats
	}

	var router *routeros.Syncer
	if *routerAddr != "" {
		router = routeros.NewSyncer(routeros.Config{Addr: *routerAddr, User: *routerUser, Password: *routerPass,
			TLS: *routerTLS, Insecure: !*routerVerify}, st, log)
	}
	opts.RouterStatus = router.Status
	if *apiOnInform {
		opts.APIOnLAN = *lanAPIURL
	}

	ui, err := web.New(st, ctl, gen, opts, log)
	if err != nil {
		log.Error("web", "err", err)
		os.Exit(1)
	}

	if *demoMode {
		sim := demo.New(st, ctl)
		if err := sim.Seed(ctx); err != nil {
			log.Error("demo seed", "err", err)
			os.Exit(1)
		}
		now := time.Now()
		log.Info("demo: simulating the last 7 days (can take up to a minute)")
		if err := sim.Backfill(ctx, now.Add(-7*24*time.Hour), now.Add(-3*time.Hour), 5*time.Minute); err == nil {
			err = sim.Backfill(ctx, now.Add(-3*time.Hour), time.Now(), time.Minute)
		} else {
			log.Error("demo backfill", "err", err)
			os.Exit(1)
		}
		go sim.Run(ctx, 10*time.Second)
		log.Info("demo ready: open the web UI", "addr", *webAddr)
	}

	informMux := http.NewServeMux()
	informMux.Handle("POST /inform", ctl)
	informMux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })
	if *apiOnInform {
		informMux.Handle("/api/", ui.APIHandler())
	}

	servers := []*http.Server{
		{Addr: *webAddr, Handler: ui, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second},
	}
	if *informAddr != "" {
		servers = append(servers, &http.Server{Addr: *informAddr, Handler: informMux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second})
	}
	errc := make(chan error, len(servers))
	for _, s := range servers {
		go func(s *http.Server) {
			log.Info("listening", "addr", s.Addr)
			if err := s.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}(s)
	}

	if syslogSrv != nil {
		go func() {
			if err := syslogSrv.Run(ctx, *syslogAddr, *syslogKeep); err != nil {
				errc <- fmt.Errorf("syslog: %w", err)
			}
		}()
	}
	go ctl.RunScanSchedule(ctx) // routine RF quick scans; off unless enabled on the RF page
	go ctl.RunMemWatch(ctx)     // AP memory watchdog; warn-only unless set otherwise in Settings

	if router != nil {
		if *routerUser == "" || *routerPass == "" {
			log.Warn("router lease sync: -router-user/-router-password not set; skipping")
		} else {
			go router.Run(ctx, *routerEvery)
		}
	}

	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			if err := st.Prune(ctx, time.Now(), *retention, *evRetention); err != nil {
				log.Warn("prune", "err", err)
			}
			if err := st.PruneRF(ctx, time.Now(), *retention, *evRetention); err != nil {
				log.Warn("prune rf", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()

	select {
	case <-ctx.Done():
	case err := <-errc:
		log.Error("server", "err", err)
	}
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, s := range servers {
		s.Shutdown(shut)
	}
}

// syslogDevices maps each AP's hash_id to its syslog key for the receiver.
// Both come from the old controller's device document (imported); hash_id
// is also in every inform, so devices adopted later are covered once they
// report and a syslog_key is set.
func syslogDevices(st *store.Store) syslogd.Devices {
	return func(ctx context.Context) ([]syslogd.Device, error) {
		devs, err := st.Devices(ctx)
		if err != nil {
			return nil, err
		}
		var out []syslogd.Device
		for _, d := range devs {
			sd := syslogd.Device{MAC: d.MAC, Name: d.Name, IP: d.IP, HashID: strings.ToLower(d.Doc.String("hash_id"))}
			if sd.HashID == "" && d.LastInform != "" {
				var inf struct {
					HashID string `json:"hash_id"`
				}
				if json.Unmarshal([]byte(d.LastInform), &inf) == nil {
					sd.HashID = strings.ToLower(inf.HashID)
				}
			}
			if k, err := hex.DecodeString(d.Doc.String("syslog_key")); err == nil && len(k) == 32 {
				sd.Key = k
			}
			out = append(out, sd)
		}
		return out, nil
	}
}
