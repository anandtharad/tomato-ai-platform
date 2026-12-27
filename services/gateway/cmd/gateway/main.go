package main

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"tomato/gateway/internal/cache"
	"tomato/gateway/internal/console"
	"tomato/gateway/internal/cpu"
	"tomato/gateway/internal/ledger"
	"tomato/gateway/internal/limits"
	"tomato/gateway/internal/pii"
	"tomato/gateway/internal/provider"
	"tomato/gateway/internal/route"
	"tomato/gateway/internal/server"
	"tomato/gateway/internal/store"
	"tomato/gateway/internal/trace"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func number(k string, def float64) float64 {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil {
		slog.Error("not a number", "variable", k)
		os.Exit(1)
	}
	return n
}

func ms(k string, def float64) time.Duration {
	return time.Duration(number(k, def)) * time.Millisecond
}

// beside keeps a companion program running until ctx ends.
func beside(ctx context.Context, argv []string) {
	for ctx.Err() == nil {
		c := exec.CommandContext(ctx, argv[0], argv[1:]...)
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		// It needs none of the gateway's secrets.
		c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/tmp", "MALLOC_ARENA_MAX=2", "PYTHONDONTWRITEBYTECODE=1", "THREADS=" + env("MODEL_THREADS", strconv.Itoa(cpu.Threads())),
			// Python sees the whole host, not our share of it.
			"AT_ONCE=" + strconv.Itoa(max(1, int(cpu.Allowed())/cpu.Threads()))}
		if err := c.Run(); ctx.Err() == nil {
			slog.Error("the model service stopped; starting it again", "err", err)
			time.Sleep(2 * time.Second)
		}
	}
}

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("gateway stopped", "err", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if os.Getenv("GOMAXPROCS") == "" {
		runtime.GOMAXPROCS(max(1, int(math.Ceil(cpu.Allowed()))))
	}

	catalog, err := provider.Load(os.Getenv("CATALOG_PATH"), os.Getenv("MOCK_LLM_URL"))
	if err != nil {
		return err
	}
	if catalog.Mock {
		slog.Warn("MOCK MODE: no real model is being called")
	}
	st, err := store.Open(ctx, os.Getenv("DATABASE_URL"), os.Getenv("KEY_PEPPER"))
	if err != nil {
		return err
	}
	defer st.Close()
	go st.Watch(ctx)

	opt, err := redis.ParseURL(env("REDIS_URL", "redis://localhost:6379/0"))
	if err != nil {
		return err
	}
	opt.PoolSize = 100
	rdb := redis.NewClient(opt)
	defer rdb.Close()

	globalCap := int64(-1)
	if v := number("GLOBAL_DAILY_CAP_INR", 500); v >= 0 {
		globalCap = int64(v * 1e6)
	}
	// The account of what is spent is kept in Postgres. LEDGER=off goes back to budgets that
	// rest on Redis alone, and are forgotten if it is.
	limiter := &limits.Limiter{Redis: rdb, GlobalCap: globalCap, Now: time.Now}
	var book *ledger.Book
	if env("LEDGER", "on") == "off" {
		limiter.NoBooks = true
		slog.Warn("the spending ledger is off: budgets start again at zero if Redis is lost")
	} else {
		book = ledger.New(st.Pool())
		limiter.Books = book
	}
	recorder := trace.NewRecorder(rdb, 8192)
	go recorder.Run()
	s := server.New(&server.Server{
		Config: server.Config{
			FXInrPerUSD: number("INR_PER_USD", 92.95), EvalHooks: os.Getenv("EVAL_HOOKS_ENABLED") == "true", HookPerMinute: int(number("EVAL_HOOKS_PER_MINUTE", 120)),
			Chaos: env("CHAOS_ENABLED", "true") == "true", MaxInflight: int(number("MAX_INFLIGHT", 2000)), TeamInflight: int(number("TEAM_MAX_INFLIGHT", 0)),
			TTFTTimeout: ms("TTFT_TIMEOUT_MS", 8000), IdleTimeout: ms("IDLE_TIMEOUT_MS", 20000), TotalTimeout: ms("TOTAL_TIMEOUT_MS", 120000),
			ShadowMicro: int64(number("SHADOW_BUDGET_INR", 100) * 1e6),
		},
		Store: st, Limits: limiter, Book: book,
		Router: route.New(catalog, time.Now), Client: provider.NewClient(), Recorder: recorder,
	})

	models := env("MODELS_URL", os.Getenv("GUARD_URL")) // the older name still works
	if cmd := strings.Fields(os.Getenv("MODELS_COMMAND")); models == "" && len(cmd) > 0 && cmd[0] != "off" {
		// A small host has room for one container, so the model service runs in it.
		// What it is sent never leaves the machine.
		models = "http://127.0.0.1:8082"
		go beside(ctx, cmd)
	}
	if u := models; u != "" {
		s.PIIModel = pii.NewModel(u)
	}

	if env("CACHE_ENABLED", "true") == "true" {
		s.Cache = &cache.Cache{Redis: rdb, MaxEntries: int64(number("CACHE_MAX_ENTRIES", 5000))}
		if models != "" {
			s.Cache.Remote = cache.NewRemote(models)
		}
		if u := os.Getenv("CACHE_REDIS_URL"); u != "" {
			o, err := redis.ParseURL(u)
			if err != nil {
				return err
			}
			own := redis.NewClient(o)
			defer own.Close()
			s.Cache.Redis = own
		}
		if dir := os.Getenv("CACHE_MODELS_DIR"); dir != "" && dir != "none" {
			if s.Cache.Models, err = cache.LoadModels(dir); err != nil {
				slog.Error("question models did not load; the cache matches word for word only", "err", err)
				s.Cache.Models = nil
			}
		}
	}

	go s.ReportHealth(ctx)
	if s.PIIModel != nil {
		go s.PIIModel.KeepWarm(ctx, 20*time.Second)
	}
	if s.Cache != nil {
		go s.Cache.KeepWarm(ctx, 20*time.Second)
	}
	// Small deployments can run the dashboard here instead of as its own service.
	ingested := make(chan struct{})
	if pw := os.Getenv("CONSOLE_PASSWORD"); pw != "" {
		c, err := console.New(ctx, st, rdb, pw, "http://127.0.0.1:"+env("PORT", "8080"))
		if err != nil {
			return err
		}
		s.Console = c.Handler()
		go func() { defer close(ingested); c.Run(ctx) }()
	} else {
		close(ingested)
	}

	api := &http.Server{Addr: env("LISTEN_ADDR", ":"+env("PORT", "8080")), Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 2 * time.Minute}
	metrics := &http.Server{Addr: env("METRICS_ADDR", ":9090"), Handler: s.Metrics(), ReadHeaderTimeout: 5 * time.Second}
	errs := make(chan error, 2)
	for _, srv := range []*http.Server{api, metrics} {
		go func() {
			if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				errs <- err
			}
		}()
	}
	slog.Info("gateway ready", "addr", api.Addr, "providers", catalog.Names())
	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
	}
	// Let streams finish, then make sure every rupee and trace is written.
	drain, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	err = api.Shutdown(drain)
	s.Drain()
	if err == nil {
		recorder.Close()
	}
	_ = metrics.Close()
	<-ingested
	return err
}
