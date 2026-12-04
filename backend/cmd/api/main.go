package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/paula-dot/kenya-admin-boundaries-api/internal/cache"
	"github.com/paula-dot/kenya-admin-boundaries-api/internal/config"
	"github.com/paula-dot/kenya-admin-boundaries-api/internal/handler"
	"github.com/paula-dot/kenya-admin-boundaries-api/internal/middleware"
	"github.com/paula-dot/kenya-admin-boundaries-api/internal/repository"
	"github.com/paula-dot/kenya-admin-boundaries-api/internal/repository/postgres"
	"github.com/paula-dot/kenya-admin-boundaries-api/internal/service"
	"github.com/paula-dot/kenya-admin-boundaries-api/internal/storage"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	// 1. Initialize Context
	ctx := context.Background()

	// 2. Load Configuration
	cfg, err := config.LoadConfig(".")
	if err != nil {
		log.Fatalf("Unable to load configuration: %v\n", err)
	}

	if cfg.Port == "" {
		cfg.Port = "8080"
	}
	if cfg.DBUrl == "" {
		// keep a sensible fallback for environments where .env is not present
		cfg.DBUrl = "postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable"
	}

	// Print final DSN but redact the password when possible
	if u, err := url.Parse(cfg.DBUrl); err == nil {
		if u.User != nil {
			username := u.User.Username()
			// replace password with REDACTED for safe logging
			u.User = url.UserPassword(username, "REDACTED")
		}
		log.Printf("Using DATABASE_URL: %s\n", u.String())
	} else {
		log.Printf("Using DATABASE_URL (unparsed): %s\n", cfg.DBUrl)
	}

	// 3. Database Connection Pooling (pgxpool tuned for Lakebase Postgres)
	poolCfg, err := pgxpool.ParseConfig(cfg.DBUrl)
	if err != nil {
		log.Fatalf("Unable to parse DATABASE_URL: %v\n", err)
	}
	// Neon's pooled endpoint (-pooler) uses PgBouncer in transaction mode; disable implicit
	// protocol prepared-statement caching across pooled connections and allow scale-to-zero.
	if strings.Contains(poolCfg.ConnConfig.Host, "-pooler") {
		poolCfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	}
	poolCfg.MinConns = 0
	poolCfg.MaxConnIdleTime = 5 * time.Minute

	dbPool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		log.Fatalf("Unable to create database connection pool: %v\n", err)
	}
	defer dbPool.Close()

	if err := dbPool.Ping(ctx); err != nil {
		log.Fatalf("Unable to ping database: %v\n", err)
	}
	log.Println("Successfully connected to database!")

	// Create sqlc-generated Queries (used by SpatialService)
	sqlcQueries := postgres.New(dbPool)

	pgRepo := postgres.NewCountyRepository(dbPool)
	// create constituency repository and service so router can list constituencies
	consRepo := postgres.NewConstituencyRepository(dbPool)
	// create sub-county repository
	subCountyRepo := postgres.NewSubCountyRepository(dbPool)
	// create ward repository
	wardRepo := postgres.NewWardRepository(dbPool)

	// Initialize thread-safe in-process cache for GeoJSON and reference metadata
	inMemoryCache := cache.NewInMemoryCache()
	defer inMemoryCache.Close()

	// Initialize in-process rate limiter (60 requests per minute per IP)
	rateLimiter := middleware.NewInProcessRateLimiter(60, time.Minute)
	defer rateLimiter.Close()

	spatialRepo := &repository.SpatialRepository{DB: dbPool}

	// All services utilize the high-speed in-process cache
	countySvc := service.NewCountyService(pgRepo, inMemoryCache, spatialRepo)
	consSvc := service.NewConstituencyService(consRepo, inMemoryCache)
	spatialSvc := service.NewSpatialService(sqlcQueries, inMemoryCache)
	subCountySvc := service.NewSubCountyService(subCountyRepo, inMemoryCache)
	wardSvc := service.NewWardService(wardRepo, inMemoryCache)

	// Initialize Neon Object Storage (S3-compatible path-style client)
	objectStore, storeErr := storage.NewObjectStore(
		ctx,
		cfg.AWSAccessKeyID,
		cfg.AWSSecretAccessKey,
		cfg.AWSEndpointURLS3,
		cfg.AWSRegion,
		cfg.ObjectStorageBucket,
	)
	if storeErr != nil {
		log.Printf("Neon Object Storage disabled: %v\n", storeErr)
	} else {
		log.Printf("Neon Object Storage enabled (bucket=%s, region=%s)\n", objectStore.Bucket(), cfg.AWSRegion)
	}

	exportRepo := postgres.NewExportRepository(dbPool)

	// Start or connect to the local @neon/realtime/server query sealer so NEON_REALTIME_SECRET
	// stays strictly server-side while Go serves the unified HTTP/SPA port.
	signerURL, stopSigner := startRealtimeSignerIfNeeded(cfg)
	if stopSigner != nil {
		defer stopSigner()
	}

	// Use the handler.AppServices type so SetupRouter can register explicit handlers
	svc := &handler.AppServices{
		County:       countySvc,
		Constituency: consSvc,
		Spatial:      spatialSvc,
		SubCounty:    subCountySvc,
		Ward:         wardSvc,
		Export:       handler.NewExportHandler(countySvc, exportRepo, objectStore, cfg.NeonRealtimeURL, signerURL),
	}

	// wire svc into handlers/router and apply rate limiter + HTTP cache headers middleware to /api/v1
	router := handler.SetupRouter(
		svc,
		rateLimiter.Middleware(),
		middleware.HTTPCacheMiddleware(86400, 604800), // 24h max-age, 7d stale-while-revalidate
	)

	// Health endpoint (ensure SetupRouter sets other routes; this is a safe fallback)
	router.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"status": "API is up and running!",
			"env":    cfg.Environment,
		})
	})

	// Expose routes list for quick debugging
	router.GET("/__routes", func(c *gin.Context) {
		routes := router.Routes()
		type simpleRoute struct {
			Method string `json:"method"`
			Path   string `json:"path"`
		}
		out := make([]simpleRoute, 0, len(routes))
		for _, r := range routes {
			out = append(out, simpleRoute{Method: r.Method, Path: r.Path})
		}
		c.JSON(http.StatusOK, out)
	})

	// Note: route registration happens inside SetupRouter. Avoid registering the
	// same routes again here to prevent duplicate route registration panics.

	// 5. Server Initialization
	srv := &http.Server{
		Addr:    ":" + cfg.Port,
		Handler: router,
	}

	// 6. Graceful Shutdown Implementation
	go func() {
		log.Printf("Starting API server on port %s...\n", cfg.Port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Failed to listen and serve: %v\n", err)
		}
	}()

	// Wait for an interrupt signal to gracefully shut down the server
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("Shutdown signal received. Shutting down server...")

	// The context is used to inform the server it has 5 seconds to finish
	ctxShutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctxShutdown); err != nil {
		log.Fatalf("Server forced to shutdown: %v\n", err)
	}

	log.Println("Server shut down successfully")
}

// startRealtimeSignerIfNeeded launches the compiled @neon/realtime/server Node helper on localhost
// when NEON_REALTIME_SECRET is configured and no external REALTIME_SIGNER_URL was supplied.
func startRealtimeSignerIfNeeded(cfg config.Config) (string, func()) {
	if cfg.RealtimeSignerURL != "" {
		return cfg.RealtimeSignerURL, nil
	}
	if cfg.NeonRealtimeSecret == "" {
		return "", nil
	}
	const entry = "realtime-server/dist/realtime-server/src/index.js"
	if _, err := os.Stat(entry); err != nil {
		log.Printf("Neon Realtime signer not built (%s missing); skipping sidecar\n", entry)
		return "", nil
	}

	const signerPort = "18081"
	cmd := exec.Command("node", entry)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(),
		fmt.Sprintf("DATABASE_URL=%s", cfg.DBUrl),
		fmt.Sprintf("NEON_REALTIME_URL=%s", cfg.NeonRealtimeURL),
		fmt.Sprintf("NEON_REALTIME_SECRET=%s", cfg.NeonRealtimeSecret),
		fmt.Sprintf("ENVIRONMENT=%s", cfg.Environment),
		fmt.Sprintf("REALTIME_SIGNER_PORT=%s", signerPort),
	)
	if err := cmd.Start(); err != nil {
		log.Printf("Failed to start Neon Realtime signer: %v\n", err)
		return "", nil
	}
	log.Printf("Started Neon Realtime signer on 127.0.0.1:%s (pid=%d)\n", signerPort, cmd.Process.Pid)

	stop := func() {
		if cmd.Process != nil {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			_, _ = cmd.Process.Wait()
		}
	}
	return "http://127.0.0.1:" + signerPort, stop
}
