// aprova approves sign-ups across apps from one queue. The core knows no app:
// each one is a module, and the configuration turns on the ones to load.
// See README.md.
package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"gitlab.gutocarvalho.net/open/base/goweb/logkit"
	"gitlab.gutocarvalho.net/open/bolha/aprova/core"
	"gitlab.gutocarvalho.net/open/bolha/aprova/internal/healthcheck"
	"gitlab.gutocarvalho.net/open/bolha/aprova/internal/relnotes"
	_ "gitlab.gutocarvalho.net/open/bolha/aprova/modules/all"
)

// The version is X.Y.Z-BUILD: X.Y.Z from the VERSION file, BUILD the CI pipeline
// number, set at link time. A local build shows X.Y.Z-dev.
//
//go:embed VERSION
var versionFile string

// The release notes page and /release-notes.json come from CHANGELOG.md.
//
//go:embed CHANGELOG.md
var changelog string

var build = "dev"

func main() {
	probe := flag.Bool("healthcheck", false, "probe the local server and exit")
	path := flag.String("config", os.Getenv("APROVA_CONFIG"), "configuration file")
	flag.Parse()
	listen := os.Getenv("APROVA_LISTEN")
	if listen == "" {
		listen = ":8080"
	}
	if *probe {
		if err := healthcheck.Probe(listen); err != nil {
			log.Fatal(err)
		}
		return
	}
	core.Version = strings.TrimSpace(versionFile) + "-" + build
	logkit.Init("aprova", core.Version) // one JSON object per line from here on
	core.Releases = relnotes.MustParse(changelog)
	if *path == "" {
		logkit.Fatal(errors.New("set APROVA_CONFIG or -config"))
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	// The database first: it keeps the last good copy of aprova.yaml (decision 0007).
	file, err := core.OpenConfigFile(ctx, *path)
	if err != nil {
		logkit.Fatal(err)
	}
	cfg := file.Config()
	srv, err := core.New(ctx, cfg, core.Options{ConfigFile: file})
	if err != nil {
		logkit.Fatal(err)
	}
	defer srv.Close()
	srv.Run(ctx)
	log.Printf("aprova %s listening on %s, modules %v", core.Version, cfg.Listen, cfg.Enabled())
	m := srv.Metrics()
	if err := m.Start(ctx, cfg.Metrics.Listen); err != nil {
		logkit.Fatal(err)
	}
	hs := newHTTPServer(cfg.Listen, m.HTTP(srv.Handler()))
	if err := srv.Serve(ctx, hs); err != nil {
		logkit.Fatal(err)
	}
}

// newHTTPServer holds the panel's timeouts and header limit. MaxHeaderBytes is looser than
// the template's 16 KiB because the edge forwards every cookie of the parent domain; it
// still beats Go's default of 1 MiB.
func newHTTPServer(addr string, h http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 2 * time.Minute, IdleTimeout: 60 * time.Second,
		MaxHeaderBytes: 64 << 10}
}
