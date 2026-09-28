package main

import (
	"context"
	"flag"
	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/translink"
	"log"
	"math/rand"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

func main() {
	once := flag.Bool("once", false, "fetch one snapshot of each feed")
	inspect := flag.Bool("inspect", false, "decode/count feeds without publishing")
	flag.Parse()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	source := businput.Env("BUS_INPUT_SOURCE_ID", "translink")
	subject, e := businput.Subject(businput.Env("XACT_TENANT", "default"), businput.Env("XACT_SCOPE", "default"), source)
	if e != nil {
		log.Fatal(e)
	}
	client := translink.Client{Key: os.Getenv("TRANSLINK_API_KEY")}
	if client.Key == "" {
		log.Fatal("TRANSLINK_API_KEY required")
	}
	var send func(context.Context, businput.Batch) error
	if !*inspect {
		nc, e := businput.ConnectFromEnv("translink-adapter")
		if e != nil {
			log.Fatal(e)
		}
		defer nc.Drain()
		send = func(c context.Context, b businput.Batch) error { return businput.Send(c, nc, subject, b) }
	}
	var wg sync.WaitGroup
	for _, stream := range []string{"positions", "trips", "alerts"} {
		wg.Add(1)
		go func(stream string) {
			defer wg.Done()
			interval := 30 * time.Second
			setting := "TRANSLINK_POLL_INTERVAL"
			if stream == "alerts" {
				interval = 60 * time.Second
				setting = "TRANSLINK_ALERT_POLL_INTERVAL"
			}
			if v := os.Getenv(setting); v != "" {
				if d, e := time.ParseDuration(v); e == nil && d >= 10*time.Second {
					interval = d
				}
			}
			backoff := interval
			for {
				raw, e := client.Fetch(ctx, stream)
				count := 0
				if e == nil {
					var batches []businput.Batch
					batches, e = translink.Normalize(raw, source, stream)
					if e == nil {
						for _, b := range batches {
							count += len(b.Events)
							if send != nil {
								if e = send(ctx, b); e != nil {
									break
								}
							}
						}
					}
				}
				wait := interval
				if e != nil {
					log.Printf("%s: %v", stream, e)
					wait = backoff
					backoff *= 2
					if backoff > 10*time.Minute {
						backoff = 10 * time.Minute
					}
					if h, ok := e.(translink.HTTPError); ok {
						if h.Status == 401 || h.Status == 403 {
							wait = 15 * time.Minute
						}
						if h.RetryAfter > wait {
							wait = h.RetryAfter
						}
					}
				} else {
					log.Printf("%s: %d entities processed", stream, count)
					backoff = interval
				}
				if *once || *inspect {
					return
				}
				timer := time.NewTimer(wait + time.Duration(rand.Intn(1000))*time.Millisecond)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}(stream)
	}
	wg.Wait()
}
