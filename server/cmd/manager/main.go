package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"

	"sub2api-manager/server/control"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("manager stopped", "reason", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	dsn := os.Getenv("MANAGER_DATABASE_URL")
	if dsn == "" {
		password := os.Getenv("MANAGER_POSTGRES_PASSWORD")
		if password == "" {
			return errors.New("MANAGER_DATABASE_URL or MANAGER_POSTGRES_PASSWORD is required")
		}
		dsn = (&url.URL{
			Scheme: "postgres", Host: "postgres:5432", Path: "/manager",
			User: url.UserPassword("manager", password), RawQuery: "sslmode=disable",
		}).String()
	}
	key, err := base64.StdEncoding.DecodeString(os.Getenv("MANAGER_ENCRYPTION_KEY"))
	if err != nil || len(key) != 32 {
		return errors.New("MANAGER_ENCRYPTION_KEY must contain 32 base64-encoded bytes")
	}
	secure := true
	if value := os.Getenv("MANAGER_SECURE_COOKIES"); value != "" {
		secure, err = strconv.ParseBool(value)
		if err != nil {
			return errors.New("MANAGER_SECURE_COOKIES must be a boolean")
		}
	}
	allowed, err := allowedNetworks(os.Getenv("MANAGER_ALLOW_PRIVATE_CIDRS"))
	if err != nil {
		return err
	}
	webDir := envDefault("MANAGER_WEB_DIR", "dashboard/dist")
	if file, err := os.Stat(filepath.Join(webDir, "index.html")); err != nil || file.IsDir() {
		return errors.New("dashboard build is missing, set MANAGER_WEB_DIR to the dashboard dist directory")
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return errors.New("could not configure PostgreSQL")
	}
	defer db.Close()
	db.SetMaxOpenConns(32)
	db.SetMaxIdleConns(8)
	db.SetConnMaxIdleTime(5 * time.Minute)

	store, err := control.NewStore(db, key)
	if err != nil {
		return err
	}
	auth := control.NewAuth(store, secure)
	startup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := store.Migrate(startup); err != nil {
		return errors.New("could not connect to or migrate PostgreSQL; verify database URL and permissions")
	}
	if err := auth.Bootstrap(startup, envDefault("MANAGER_ADMIN_USER", "admin"), os.Getenv("MANAGER_ADMIN_PASSWORD")); err != nil {
		return err
	}

	app := control.New(store, auth, allowed)
	app.SetLocalBillingURL(os.Getenv("MANAGER_LOCAL_SUB2API_URL"))
	if cache := billingRedis(os.Getenv("MANAGER_REDIS_URL")); cache != nil {
		defer cache.Close()
		app.SetBillingCache(cache)
	}
	api := app.Handler()
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	mux.Handle("/healthz", api)
	mux.Handle("/", dashboard(webDir))
	server := &http.Server{
		Addr: envDefault("MANAGER_LISTEN", "127.0.0.1:8098"), Handler: mux,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 90 * time.Second,
		IdleTimeout: 60 * time.Second, MaxHeaderBytes: 64 << 10,
	}
	workerCtx, stopWorker := context.WithCancel(ctx)
	defer stopWorker()
	go app.RunWorker(workerCtx)
	fail := make(chan error, 1)
	go func() { fail <- server.ListenAndServe() }()
	slog.Info("manager ready to accept requests", "address", server.Addr)
	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return server.Shutdown(shutdown)
	case err := <-fail:
		return fmt.Errorf("HTTP listener: %w", err)
	}
}

func billingRedis(raw string) *redis.Client {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	opts, err := redis.ParseURL(raw)
	if err != nil {
		// 地址中可能含有密码，不把解析错误原文写入日志。
		slog.Warn("invalid MANAGER_REDIS_URL, billing cache disabled")
		return nil
	}
	// 按需连接，缓存故障时尽快回到原站读取，不阻塞管理台启动。
	opts.DialTimeout = 300 * time.Millisecond
	opts.DialerRetries = 1
	opts.MaxRetries = -1
	opts.ReadTimeout = time.Second
	opts.WriteTimeout = time.Second
	opts.PoolTimeout = time.Second
	opts.ContextTimeoutEnabled = true
	return redis.NewClient(opts)
}

func dashboard(dir string) http.Handler {
	handler := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			handler.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		if filepath.Ext(r.URL.Path) != "" && r.URL.Path != "/index.html" {
			handler.ServeHTTP(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join(dir, "index.html"))
	})
}

func allowedNetworks(raw string) ([]netip.Prefix, error) {
	out := []netip.Prefix{}
	for _, value := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' }) {
		prefix, err := netip.ParsePrefix(value)
		if err != nil || prefix.Bits() == 0 {
			return nil, errors.New("invalid MANAGER_ALLOW_PRIVATE_CIDRS entry")
		}
		out = append(out, prefix.Masked())
	}
	return out, nil
}

func envDefault(name, fallback string) string {
	if raw := os.Getenv(name); raw != "" {
		return raw
	}
	return fallback
}
