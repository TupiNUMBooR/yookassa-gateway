// main.go
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	ossignal "os/signal"
	"syscall"
	"time"

	"github.com/tupinumboor/go-logger"
)

var version = "dev"

const appName = "yookassa-gateway"
const dbPath = "/data/yookassa-gateway.sqlite"
const listenAddr = ":8080"

func run() error {
	shop, secret := os.Getenv("YOOKASSA_SHOP_ID"), os.Getenv("YOOKASSA_SECRET_KEY")
	if shop == "" || secret == "" {
		return errors.New("YOOKASSA_SHOP_ID and YOOKASSA_SECRET_KEY are required")
	}
	base := os.Getenv("YOOKASSA_API_URL")
	if base == "" {
		base = defaultAPI
	}
	if !validURL(base, false) {
		return errors.New("invalid YOOKASSA_API_URL")
	}
	returnURL, callbackURL := os.Getenv("YOOKASSA_RETURN_URL"), os.Getenv("YOOKASSA_CALLBACK_URL")
	if !validURL(returnURL, true) {
		return errors.New("YOOKASSA_RETURN_URL must be an HTTPS URL")
	}
	if !validURL(callbackURL, false) {
		return errors.New("YOOKASSA_CALLBACK_URL must be an HTTP or HTTPS URL")
	}
	if err := os.MkdirAll("/data", 0700); err != nil {
		return err
	}
	store, err := openStorage(dbPath)
	if err != nil {
		return err
	}
	defer store.db.Close()
	svc := newService(store, &gateway{base, shop, secret, httpClient()})
	svc.returnURL, svc.callbackURL = returnURL, callbackURL
	ctx, cancel := ossignal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	server := &http.Server{Addr: listenAddr, Handler: svc.routes(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 45 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	errCh := make(chan error, 3)
	logger.Info("Starting %s (version=%s)", appName, version)
	go func() { errCh <- svc.poll(ctx) }()
	go func() { errCh <- svc.dispatch(ctx) }()
	go func() { logger.Info("Listening on %s", listenAddr); errCh <- server.ListenAndServe() }()
	var fatal error
	remaining := 3
	select {
	case <-ctx.Done():
	case err := <-errCh:
		remaining--
		if !errors.Is(err, context.Canceled) && !errors.Is(err, http.ErrServerClosed) {
			fatal = err
		}
		cancel()
	}
	logger.Info("Shutting down %s (version=%s)", appName, version)
	shutdownCtx, stop := context.WithTimeout(context.Background(), 9*time.Second)
	defer stop()
	if err := server.Shutdown(shutdownCtx); err != nil {
		_ = server.Close()
		if fatal == nil {
			fatal = err
		}
	}
	for remaining > 0 {
		select {
		case err := <-errCh:
			remaining--
			if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, http.ErrServerClosed) && fatal == nil {
				fatal = err
			}
		case <-shutdownCtx.Done():
			return fmt.Errorf("shutdown timeout: %w", shutdownCtx.Err())
		}
	}
	logger.Info("Stopped %s (version=%s)", appName, version)
	return fatal
}
func main() {
	if err := run(); err != nil {
		logger.Error("%v", err)
		os.Exit(1)
	}
}
