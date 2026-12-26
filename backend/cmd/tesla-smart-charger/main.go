// Command tesla-smart-charger lowers the charging of Tesla vehicles when the home is close to
// its circuit limit.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	_ "time/tzdata" // the container image has no time zones, and the history is in local time

	"github.com/codesquadnest/tesla-smart-charger/backend/internal/app"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := app.Main(ctx, os.Args[1:], app.OSEnv())
	stop()
	os.Exit(code)
}
