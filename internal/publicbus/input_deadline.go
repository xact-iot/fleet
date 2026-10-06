package publicbus

import (
	"fleet-tracking/internal/businput"
	"fmt"
	"github.com/nats-io/nats.go"
	"strconv"
	"time"
)

func inputRequestDeadline(msg *nats.Msg, now time.Time) (time.Time, error) {
	deadline := now.Add(businput.RequestTimeout)
	if raw := msg.Header.Get(businput.RequestDeadlineHeader); raw != "" {
		milliseconds, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("invalid input deadline")
		}
		requested := time.UnixMilli(milliseconds)
		if requested.Before(deadline) {
			deadline = requested
		}
	}
	if !deadline.After(now) {
		return time.Time{}, fmt.Errorf("input deadline already expired in queue")
	}
	return deadline, nil
}
