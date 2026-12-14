package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/TakashiSasaki/webmux/internal/router"
	"github.com/TakashiSasaki/webmux/internal/upstream"
	"github.com/TakashiSasaki/webmux/internal/version"
)

func main() {
	log.SetOutput(os.Stderr)

	defaults := upstream.DefaultConfig()
	var (
		httpAddr         = flag.String("http", strings.TrimSpace(os.Getenv("WEBMUX_HTTP")), "Listen address for Streamable HTTP transport (e.g. 127.0.0.1:8793); if empty, uses STDIO")
		publicURL        = flag.String("public-url", strings.TrimSpace(os.Getenv("WEBMUX_PUBLIC_URL")), "Optional public HTTPS base URL for MCP serverInfo.websiteUrl and icon URLs (env: WEBMUX_PUBLIC_URL)")
		serverIconsFile  = flag.String("server-icons-file", strings.TrimSpace(os.Getenv("WEBMUX_SERVER_ICONS_FILE")), "Optional JSON file overriding MCP serverInfo.icons (env: WEBMUX_SERVER_ICONS_FILE)")
		searxngURL       = flag.String("searxng-url", defaults.SearXNGURL, "SearXNG MCP Streamable HTTP endpoint (env: WEBMUX_SEARXNG_URL)")
		yahooRealtimeURL = flag.String("yahoo-realtime-url", defaults.YahooRealtimeURL, "Yahoo! Realtime MCP Streamable HTTP endpoint (env: WEBMUX_YAHOO_REALTIME_URL)")
		xScraperURL      = flag.String("x-scraper-url", defaults.XScraperURL, "X-Scraper MCP Streamable HTTP endpoint (env: WEBMUX_X_SCRAPER_URL)")
		crawl4aiURL      = flag.String("crawl4ai-url", defaults.Crawl4AIURL, "Crawl4AI MCP Streamable HTTP endpoint (env: WEBMUX_CRAWL4AI_URL)")
		timeout          = flag.Duration("timeout", defaults.DefaultTimeout, "Default per-backend tool call timeout")
		showVersion      = flag.Bool("version", false, "Print SemVer version with build metadata and exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Println(version.String())
		return
	}

	pool := upstream.NewPool(upstream.Config{
		SearXNGURL:       *searxngURL,
		YahooRealtimeURL: *yahooRealtimeURL,
		XScraperURL:      *xScraperURL,
		Crawl4AIURL:      *crawl4aiURL,
		DefaultTimeout:   *timeout,
	})
	defer func() { _ = pool.Close() }()

	rt, err := router.NewRouterWithOptions(pool, router.Options{
		PublicBaseURL:   *publicURL,
		ServerIconsFile: *serverIconsFile,
	})
	if err != nil {
		log.Fatalf("initialize router: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if strings.TrimSpace(*httpAddr) == "" {
		if err := rt.ServeStdio(ctx); err != nil && !errors.Is(err, context.Canceled) {
			log.Fatalf("stdio server error: %v", err)
		}
		return
	}

	handler, err := rt.NewHTTPHandler()
	if err != nil {
		log.Fatalf("build http handler: %v", err)
	}

	httpServer := &http.Server{
		Addr:              *httpAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("webmux %s listening on http://%s/mcp", version.String(), *httpAddr)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			log.Fatalf("http server error: %v", err)
		}
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			log.Printf("http shutdown error: %v", err)
		}
	}
}
