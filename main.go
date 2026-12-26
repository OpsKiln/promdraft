// PromDraft edits, reviews and publishes a Prometheus configuration.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/OpsKiln/promdraft/internal/auth"
	"github.com/OpsKiln/promdraft/internal/promcfg"
	"github.com/OpsKiln/promdraft/internal/server"
	"github.com/OpsKiln/promdraft/internal/settings"
	"github.com/OpsKiln/promdraft/internal/store"
	"github.com/OpsKiln/promdraft/web"
)

var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "promdraft:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	command := ""
	if len(args) > 0 {
		command = args[0]
	}
	switch command {
	case "", "serve":
		return serve()
	case "version":
		fmt.Println("promdraft", version)
		return nil
	case "healthcheck":
		return healthcheck()
	case "reset-password":
		if len(args) != 2 {
			return errors.New("usage: promdraft reset-password USERNAME < new-password.txt")
		}
		return resetPassword(args[1])
	}
	return fmt.Errorf("unknown command %q; use serve, reset-password, healthcheck or version", command)
}

func serve() error {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cfg, err := settings.Load()
	if err != nil {
		return err
	}
	dir, err := promcfg.Open(cfg.ConfigFile, cfg.PrometheusDir)
	if err != nil {
		return fmt.Errorf("%w\nSet PROMDRAFT_CONFIG_FILE to the path of your prometheus.yml", err)
	}
	defer dir.Root.Close()
	readable, writable := dir.Check()
	if readable != nil {
		return fmt.Errorf("cannot read %s: %w\nSet PROMDRAFT_CONFIG_FILE to the path of your prometheus.yml. In a container, mount the whole directory, not only the file", dir.File(), readable)
	}
	if writable != nil {
		log.Warn("the configuration is read-only, so publishing will fail", "file", dir.File(), "error", writable)
	}
	db, err := store.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer db.Close()
	app, err := server.New(cfg, dir, db, web.Dist(), version, log)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Recover(ctx); err != nil {
		return err
	}
	if cfg.AllowHTTP {
		log.Warn("PROMDRAFT_ALLOW_HTTP is on: passwords travel without encryption")
	}
	srv := &http.Server{
		Addr: cfg.Listen, Handler: app.Handler(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 4 * time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10,
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	done := make(chan error, 1)
	go func() {
		log.Info("listening", "address", cfg.Listen, "tls", cfg.TLSCert != "", "version", version)
		if cfg.TLSCert != "" {
			done <- srv.ListenAndServeTLS(cfg.TLSCert, cfg.TLSKey)
		} else {
			done <- srv.ListenAndServe()
		}
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	// Wait for a running publish, so that files are never half written.
	wait, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	return srv.Shutdown(wait)
}

// resetPassword reads the password from standard input, because command line
// arguments are visible to other users of the computer.
func resetPassword(name string) error {
	cfg, err := settings.Load()
	if err != nil {
		return err
	}
	db, err := store.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer db.Close()
	u, err := db.UserByName(name)
	if err != nil {
		return err
	}
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	password := strings.TrimRight(line, "\r\n")
	if err := auth.CheckPassword(u.Username, password); err != nil {
		return err
	}
	if err := db.SetPassword(u.ID, auth.Hash(password), true); err != nil {
		return err
	}
	return db.Log("(command line)", "", "password reset", u.Username)
}

func healthcheck() error {
	cfg, err := settings.Load()
	if err != nil {
		return err
	}
	_, port, ok := strings.Cut(cfg.Listen[strings.LastIndexByte(cfg.Listen, ']')+1:], ":")
	if !ok {
		return errors.New("PROMDRAFT_LISTEN has no port")
	}
	if cfg.TLSCert != "" {
		return nil // The certificate names the public host, not this address.
	}
	client := &http.Client{Timeout: 3 * time.Second}
	res, err := client.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", res.StatusCode)
	}
	return nil
}
