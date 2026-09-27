package run

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"fleet-tracking/internal/fleet"
	"fleet-tracking/internal/service"
	"fleet-tracking/internal/xact"
)

func Driver(kind fleet.Kind, defaultAddr string) {
	if os.Getenv("FLEET_INGEST_TOKEN") == "" {
		log.Fatal("FLEET_INGEST_TOKEN is required")
	}
	addr := os.Getenv("FLEET_LISTEN_ADDR")
	if addr == "" {
		addr = defaultAddr
	}
	publisher, closeNATS, err := xact.ConnectFromEnv()
	if err != nil {
		log.Fatal(err)
	}
	defer closeNATS()
	s := service.New(kind, publisher)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go s.PublishUpdates(ctx)
	server := &http.Server{Addr: addr, Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		server.Shutdown(shutdownCtx)
	}()
	log.Printf("%s driver listening on %s", kind, addr)
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
