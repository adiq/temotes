// Command temotes serves the temotes HTTP API.
//
// Usage:
//
//	temotes [serve]                          run the server (default)
//	temotes healthcheck [-url URL] [-timeout D]
//	                                         GET the readiness endpoint; exit 0 on 200, else 1
//	temotes openapi [-format json|yaml] [-o FILE]
//	                                         print the v2 OpenAPI document
//	temotes version                          print version information
//
// Configuration comes from the environment (see internal/config). Build
// metadata is injected with
//
//	go build -ldflags "-X main.version=v2.0.0 -X main.revision=$(git rev-parse HEAD)"
//
// and falls back to the module build information.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
)

// Set with -ldflags "-X main.version=... -X main.revision=...".
var (
	version  = ""
	revision = ""
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], env{getenv: os.Getenv, readFile: os.ReadFile, stdout: os.Stdout, stderr: os.Stderr})
	stop()
	os.Exit(code)
}

// env is the process environment, injected so tests never touch the real one.
type env struct {
	getenv   func(string) string
	readFile func(string) ([]byte, error)
	stdout   io.Writer
	stderr   io.Writer
	// serve-only test hooks
	hooks serveHooks
}

const usage = `usage: temotes [command] [flags]

commands:
  serve         run the server (default)
  healthcheck   [-url URL] [-timeout DURATION]
                GET the readiness endpoint; exit 0 on HTTP 200, else 1
  openapi       [-format json|yaml] [-o FILE]
                print the v2 OpenAPI document (no configuration needed)
  version       print version information
`

func run(ctx context.Context, args []string, e env) int {
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		if len(args) > 0 {
			fmt.Fprintf(e.stderr, "temotes serve: unexpected arguments %q\n\n%s", args, usage)
			return 2
		}
		return serve(ctx, e)
	case "healthcheck":
		return healthcheck(ctx, args, e)
	case "openapi":
		return openapi(args, e)
	case "version":
		v, r := buildInfo()
		fmt.Fprintf(e.stdout, "temotes %s (revision %s, %s %s/%s)\n", v, orUnknown(r), runtime.Version(), runtime.GOOS, runtime.GOARCH)
		return 0
	case "help", "-h", "-help", "--help":
		fmt.Fprint(e.stdout, usage)
		return 0
	default:
		fmt.Fprintf(e.stderr, "temotes: unknown command %q\n\n%s", cmd, usage)
		return 2
	}
}

// buildInfo returns the version and revision: the -ldflags values when set,
// else what the Go toolchain recorded.
func buildInfo() (v, r string) {
	v, r = version, revision
	if bi, ok := debug.ReadBuildInfo(); ok {
		if v == "" && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			v = bi.Main.Version
		}
		if r == "" {
			modified := false
			for _, s := range bi.Settings {
				switch s.Key {
				case "vcs.revision":
					r = s.Value
				case "vcs.modified":
					modified = s.Value == "true"
				}
			}
			if r != "" && modified {
				r += "-dirty"
			}
		}
	}
	if v == "" {
		v = "dev"
	}
	return v, r
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
