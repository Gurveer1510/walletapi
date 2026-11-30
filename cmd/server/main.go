package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Gurveer1510/walletapi/internal/api"
	wallet "github.com/Gurveer1510/walletapi/internal/wallet/store"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(logger); err != nil {
		logger.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) (runErr error) {
	databasePath := os.Getenv("DB_PATH")
	if databasePath == "" {
		databasePath = "wallet.db"
	}
	address := os.Getenv("ADDR")
	if address == "" {
		address = ":8080"
	}

	startupContext, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	store, err := wallet.Open(startupContext, databasePath)
	cancel()
	if err != nil {
		return err
	}
	defer func() { runErr = errors.Join(runErr, store.Close()) }()

	server := &http.Server{
		Addr:              address,
		Handler:           api.NewHandler(store, logger),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	serverErrors := make(chan error, 1)
	go func() {
		serverErrors <- server.ListenAndServe()
	}()
	logger.Info("starting wallet API", "address", address, "database", databasePath)

	select {
	case err := <-serverErrors:
		return fmt.Errorf("serve HTTP: %w", err)
	case <-ctx.Done():
		shutdownContext, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownContext); err != nil {
			return errors.Join(fmt.Errorf("shutdown HTTP: %w", err), server.Close())
		}
		if err := <-serverErrors; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}

	return nil
}
