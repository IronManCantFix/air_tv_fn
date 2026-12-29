package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/IronManCantFix/air_tv_fn/internal/app"
)

var (
	version = "dev"
	commit  = "unknown"
	// bundleID is injected at build time from third_party/versions.env. A one-click
	// binary update is refused when the new binary expects a different companion set
	// (adb / ffmpeg / MediaMTX / scrcpy-server), because those only change via .fpk.
	bundleID = "dev"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("airtv", flag.ContinueOnError)
	showVersion := fs.Bool("version", false, "print version information and exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "airtv: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if *showVersion {
		fmt.Printf("airtv %s (%s) bundle=%s\n", version, commit, bundleID)
		return 0
	}

	paths, err := app.PathsFromEnv()
	if err != nil {
		fmt.Fprintf(os.Stderr, "airtv: %v\n", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	if err := app.Run(ctx, paths, app.RunOptions{
		Version:    version,
		Commit:     commit,
		BundleID:   bundleID,
		BasePrefix: "/app/airtv",
	}); err != nil {
		fmt.Fprintf(os.Stderr, "airtv: %v\n", err)
		return 1
	}
	return 0
}
