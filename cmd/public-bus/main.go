package main

import (
	"fleet-tracking/internal/fleet"
	"fleet-tracking/internal/run"
)

func main() { run.Driver(fleet.Bus, ":8091") }
