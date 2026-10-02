package publicbus

import (
	"log"
	"time"
)

// These counts describe submissions accepted by XACT, whose ingestion is asynchronous.
type startupUpdateLog struct {
	name                                         string
	total, checked, submitted, unchanged, failed int
	started                                      time.Time
	finished                                     bool
}

type startupSyncLog struct {
	started time.Time
	updates map[string]*startupUpdateLog
}

func newStartupSyncLog() *startupSyncLog {
	log.Printf("public bus startup: preparing route and bus-stop updates")
	return &startupSyncLog{started: time.Now(), updates: map[string]*startupUpdateLog{
		routeDeviceType: {name: "route"},
		stopDeviceType:  {name: "bus-stop"},
	}}
}

func (p *startupSyncLog) count(snapshots []snapshot) {
	if p == nil {
		return
	}
	for _, v := range snapshots {
		if update := p.updates[v.Type]; update != nil {
			update.total++
		}
	}
	for _, typ := range []string{routeDeviceType, stopDeviceType} {
		if p.updates[typ].total == 0 {
			p.begin(typ)
			p.complete(p.updates[typ], nil)
		}
	}
}

func (p *startupSyncLog) begin(typ string) {
	if p == nil {
		return
	}
	if update := p.updates[typ]; update != nil && update.started.IsZero() {
		update.started = time.Now()
		log.Printf("public bus startup: %s updates started: devices=%d", update.name, update.total)
	}
}

func (p *startupSyncLog) record(typ string, unchanged, failed bool) {
	if p == nil {
		return
	}
	update := p.updates[typ]
	if update == nil {
		return
	}
	update.checked++
	if unchanged {
		update.unchanged++
	} else if failed {
		update.failed++
	} else {
		update.submitted++
	}
	if update.checked == update.total {
		p.complete(update, nil)
	} else if update.checked%250 == 0 {
		log.Printf("public bus startup: %s updates: checked=%d/%d submitted=%d unchanged=%d failed=%d", update.name, update.checked, update.total, update.submitted, update.unchanged, update.failed)
	}
}

func (p *startupSyncLog) complete(update *startupUpdateLog, err error) {
	if update.finished {
		return
	}
	update.finished = true
	status := "finished"
	if err != nil {
		status = "stopped"
	} else if update.failed > 0 {
		status = "finished with failures"
	}
	elapsed := time.Duration(0)
	if !update.started.IsZero() {
		elapsed = time.Since(update.started).Round(time.Millisecond)
	}
	log.Printf("public bus startup: %s updates %s: checked=%d/%d submitted=%d unchanged=%d failed=%d elapsed=%s", update.name, status, update.checked, update.total, update.submitted, update.unchanged, update.failed, elapsed)
	if err != nil {
		log.Printf("public bus startup: %s updates stopped: %v", update.name, err)
	}
}

func (p *startupSyncLog) finish(err error) {
	if p == nil {
		return
	}
	for _, typ := range []string{routeDeviceType, stopDeviceType} {
		p.complete(p.updates[typ], err)
	}
	if err != nil {
		log.Printf("public bus startup: synchronization stopped after %s: %v", time.Since(p.started).Round(time.Millisecond), err)
	} else {
		log.Printf("public bus startup: synchronization submissions finished in %s", time.Since(p.started).Round(time.Millisecond))
	}
}
