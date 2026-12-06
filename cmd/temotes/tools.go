package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/adiq/temotes/internal/config"
	v2 "github.com/adiq/temotes/internal/httpapi/v2"
)

// healthcheck GETs the readiness endpoint (for Docker HEALTHCHECK in an
// image without curl). The default URL is derived from SERVER_ADDR.
func healthcheck(ctx context.Context, args []string, e env) int {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	target := fs.String("url", "", "URL to GET (default: http://127.0.0.1:<SERVER_ADDR port>/readyz)")
	timeout := fs.Duration("timeout", 4*time.Second, "request timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *target == "" {
		u, err := defaultHealthURL(e.getenv)
		if err != nil {
			fmt.Fprintf(e.stderr, "temotes healthcheck: %v\n", err)
			return 2
		}
		*target = u
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, *target, nil)
	if err != nil {
		fmt.Fprintf(e.stderr, "temotes healthcheck: %v\n", err)
		return 2
	}
	// Never go through HTTP(S)_PROXY for a local probe.
	client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(e.stderr, "temotes healthcheck: %v\n", err)
		return 1
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(e.stderr, "temotes healthcheck: %s answered %s\n", *target, resp.Status)
		return 1
	}
	return 0
}

// defaultHealthURL maps SERVER_ADDR (or SERVER_ADDR_FILE) to a loopback URL.
func defaultHealthURL(getenv func(string) string) (string, error) {
	addr := strings.TrimSpace(getenv("SERVER_ADDR"))
	if addr == "" {
		if path := strings.TrimSpace(getenv("SERVER_ADDR_FILE")); path != "" {
			if b, err := os.ReadFile(path); err == nil {
				addr = strings.TrimSpace(string(b))
			}
		}
	}
	if addr == "" {
		addr = config.DefaultServerAddr
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("SERVER_ADDR %q: %w", addr, err)
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/readyz", nil
}

// openapi prints the v2 OpenAPI document. It needs no configuration (and in
// particular no Twitch credentials); PUBLIC_BASE_URL, when set, is listed
// as the server.
func openapi(args []string, e env) int {
	fs := flag.NewFlagSet("openapi", flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	format := fs.String("format", "json", "output format: json or yaml")
	out := fs.String("o", "", "write to this file instead of stdout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	v, _ := buildInfo()
	doc, err := v2.OpenAPI(v2.Deps{Version: v, ServerURL: strings.TrimRight(strings.TrimSpace(e.getenv("PUBLIC_BASE_URL")), "/")})
	if err != nil {
		fmt.Fprintf(e.stderr, "temotes openapi: %v\n", err)
		return 1
	}
	var b []byte
	switch strings.ToLower(*format) {
	case "json":
		if b, err = json.MarshalIndent(doc, "", "  "); err == nil {
			b = append(b, '\n')
		}
	case "yaml", "yml":
		b, err = doc.YAML()
	default:
		fmt.Fprintf(e.stderr, "temotes openapi: unknown format %q (want json or yaml)\n", *format)
		return 2
	}
	if err != nil {
		fmt.Fprintf(e.stderr, "temotes openapi: %v\n", err)
		return 1
	}
	if *out == "" {
		_, err = e.stdout.Write(b)
	} else {
		err = os.WriteFile(*out, b, 0o644)
	}
	if err != nil {
		fmt.Fprintf(e.stderr, "temotes openapi: %v\n", err)
		return 1
	}
	return 0
}
