package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"fleet-tracking/internal/busconfig"
	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
	"fleet-tracking/internal/publicbus"
	"fleet-tracking/internal/xact"
)

func main() {
	importFile := flag.String("import", "", "stage a local GTFS ZIP and exit")
	routes := flag.String("routes", "", "comma-separated route IDs for CLI import")
	flag.Parse()
	startupStarted := time.Now()
	log.Printf("public bus startup: starting application")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("public bus startup: opening database and loading configuration")
	store, e := busconfig.Open(ctx, businput.Env("PUBLIC_BUS_DATABASE_URL", "sqlite:./data/public-bus.db"))
	if e != nil {
		log.Fatal(e)
	}
	defer store.Close()
	tenant := businput.Env("XACT_TENANT", "default")
	scope := businput.Env("XACT_SCOPE", "default")
	app, e := publicbus.New(ctx, store, tenant, scope, businput.Env("PUBLIC_BUS_ENVIRONMENT", "production"))
	if e != nil {
		log.Fatal(e)
	}
	defer app.Close()
	app.ImportDir = businput.Env("PUBLIC_BUS_IMPORT_DIR", "./data/imports")
	app.ProviderPredictions = os.Getenv("PUBLIC_BUS_PROVIDER_PREDICTIONS") == "true" && app.Environment != "production"
	bootstrap, e := publicbus.LoadBootstrap(os.Getenv("PUBLIC_BUS_BOOTSTRAP"))
	if e != nil {
		log.Fatal(e)
	}
	if e = app.Bootstrap(ctx, bootstrap); e != nil {
		log.Fatal(e)
	}
	if e = app.Reload(ctx); e != nil {
		log.Fatal(e)
	}
	if *importFile != "" {
		opt := gtfs.ImportOptions{}
		if *routes != "" {
			opt.RouteIDs = strings.Split(*routes, ",")
		}
		d, e := gtfs.Import(ctx, *importFile, opt)
		if e != nil {
			log.Fatal(e)
		}
		summary, e := store.SaveDataset(ctx, d, opt)
		if e != nil {
			log.Fatal(e)
		}
		log.Printf("Staged dataset %s: %d routes, %d stops, %d trips; activate in the XACT configuration widget", summary.ID, summary.Routes, summary.Stops, summary.Trips)
		return
	}
	if e = app.ConfigureLifecycleFromEnv(); e != nil {
		log.Fatal(e)
	}
	log.Printf("public bus startup: configuration loaded; connecting to XACT")
	nc, e := businput.ConnectFromEnv("public-bus-application")
	if e != nil {
		log.Fatal(e)
	}
	defer nc.Drain()
	zone := os.Getenv("XACT_ZONE")
	pub, e := xact.NewPublisher(nc, tenant, zone)
	if e != nil {
		log.Fatal(e)
	}
	app.Publisher = pub
	app.Authorizer = publicbus.XACTAuthorizer{URL: businput.Env("XACT_API_URL", "http://127.0.0.1:8080/xact")}
	log.Printf("public bus startup: waiting for new bus telemetry")
	if e = app.Connect(nc); e != nil {
		log.Fatal(e)
	}
	log.Printf("public bus startup: initialization complete in %s; starting synchronization", time.Since(startupStarted).Round(time.Millisecond))
	go app.Run(ctx)
	server := &http.Server{Addr: businput.Env("FLEET_LISTEN_ADDR", "127.0.0.1:8091"), Handler: app.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 20 * time.Second}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		server.Shutdown(c)
	}()
	log.Printf("public bus application: environment=%s scope=%s/%s listen=%s", app.Environment, tenant, scope, server.Addr)
	if e = server.ListenAndServe(); e != nil && e != http.ErrServerClosed {
		log.Fatal(e)
	}
}
