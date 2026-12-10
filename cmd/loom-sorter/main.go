package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/api"
	"github.com/zaiwuli/loom-sorter/internal/config"
	"github.com/zaiwuli/loom-sorter/internal/storage"
	"github.com/zaiwuli/loom-sorter/web"
)

func main() {
	cfg := config.Load()
	store, err := storage.Open(cfg.EffectiveSorterDataDir(), cfg.SecretKey)
	if err != nil {
		log.Fatalf("open storage: %v", err)
	}
	defer store.Close()

	srv, err := api.NewServer(cfg, store, web.DistFS())
	if err != nil {
		log.Fatalf("init server: %v", err)
	}
	defer srv.Close()

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() {
		log.Printf("loom-sorter %s listening on %s (sorter_data=%s loom_data=%s)", cfg.Version, cfg.ListenAddr, cfg.EffectiveSorterDataDir(), cfg.EffectiveLoomDataDir())
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("http listen: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
}
