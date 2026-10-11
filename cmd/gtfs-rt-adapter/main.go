package main

import (
	"context"
	"flag"
	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfsrealtime"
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
	source, key, e := businput.ProducerFromEnv()
	if e != nil {
		log.Fatal(e)
	}
	subject, e := businput.Subject(businput.Env("XACT_TENANT", "default"), businput.Env("XACT_SCOPE", "default"), source)
	if e != nil {
		log.Fatal(e)
	}
	client, e := gtfsrealtime.ClientFromEnv()
	if e != nil {
		log.Fatal(e)
	}
	var send func(context.Context, businput.Batch) error
	if !*inspect {
		nc, e := businput.ConnectFromEnv("gtfs-rt-adapter")
		if e != nil {
			log.Fatal(e)
		}
		defer nc.Drain()
		send = func(c context.Context, b businput.Batch) error { return businput.Send(c, nc, subject, b, key) }
	}
	var wg sync.WaitGroup
	for _, stream := range client.Streams() {
		wg.Add(1)
		go func(stream string) {
			defer wg.Done()
			interval := 30 * time.Second
			setting := "GTFS_RT_POLL_INTERVAL"
			if stream == "alerts" {
				interval = 60 * time.Second
				setting = "GTFS_RT_ALERT_POLL_INTERVAL"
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
					batches, e = gtfsrealtime.Normalize(raw, source, stream)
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
					if h, ok := e.(gtfsrealtime.HTTPError); ok {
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
