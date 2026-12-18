package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/lifeisperfecto/pulp"
	"github.com/lmittmann/tint"
	"github.com/pelletier/go-toml/v2"
	"golang.org/x/sync/errgroup"
)

type config struct {
	Host         netip.Addr `toml:"host"`
	Port         uint16     `toml:"port"`
	DbPath       string     `toml:"db_path"`
	LibraryPath  string     `toml:"library_path"`
	SuwayomiPath string     `toml:"suwayomi_path"`
	LogLevel     slog.Level `toml:"log_level"`
}

func readConfig(path string) (config, error) {
	c := config{
		Host:        netip.MustParseAddr("127.0.0.1"),
		Port:        8001,
		DbPath:      "./index.db",
		LibraryPath: "./library",
	}

	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return c, fmt.Errorf("read config: %w", err)
		}
		if err := toml.Unmarshal(data, &c); err != nil {
			return c, fmt.Errorf("decode config: %w", err)
		}
	}

	if !c.Host.IsValid() || c.DbPath == "" || c.LibraryPath == "" {
		return c, errors.New("host, db_path and library_path are required")
	}
	return c, nil
}

func main() {
	path := flag.String("config", "", "path to the TOML configuration file")
	flag.Parse()

	var level slog.LevelVar
	level.Set(slog.LevelError)
	slog.SetDefault(slog.New(tint.NewHandler(os.Stderr, &tint.Options{
		Level:      &level,
		TimeFormat: time.DateTime,
	})))

	c, err := readConfig(*path)
	if err == nil {
		level.Set(c.LogLevel)
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		err = run(ctx, c)
		stop()
	}
	if err != nil {
		slog.Error("failed to run pulpd", slog.Any("err", err))
		os.Exit(1)
	}
}

func run(ctx context.Context, c config) (err error) {
	for _, dir := range []string{filepath.Dir(c.DbPath), c.LibraryPath} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}

	listener, err := net.Listen("tcp", netip.AddrPortFrom(c.Host, c.Port).String())
	if err != nil {
		return err
	}
	idx, err := pulp.NewIndex(ctx, c.DbPath, c.LibraryPath, c.SuwayomiPath)
	if err != nil {
		listener.Close()
		return fmt.Errorf("open index: %w", err)
	}
	router := pulp.NewRouter(idx)
	defer func() { err = errors.Join(err, router.Close()) }()

	g, ctx := errgroup.WithContext(ctx)
	server := &http.Server{
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}

	slog.Info("starting server", "address", listener.Addr().String())
	g.Go(func() error {
		err := server.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	})
	g.Go(func() error {
		<-ctx.Done()
		return server.Shutdown(context.Background())
	})

	err = g.Wait()
	slog.Info("server stopped")
	return err
}
