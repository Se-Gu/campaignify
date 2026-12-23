// Wave 0 stub: the Gate 1 wiring replaces this file with the one-shot setup
// (migrations, then the deterministic seed). Until then it logs that it has
// nothing to do and exits 0, so services that depend on
// service_completed_successfully can start.
package main

import (
	"log/slog"
	"os"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("service", "setup")
	log.Info("nothing to do yet (wave 0 stub): no migrations or seed")
}
