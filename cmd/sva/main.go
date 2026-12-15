package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/Servora-Kit/servora/cmd/sva/internal/cli"
)

var (
	Version = "dev"
	Commit  = ""
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	code := cli.Execute(ctx, cli.DefaultStreams(), nil, Version, Commit)
	os.Exit(code)
}
