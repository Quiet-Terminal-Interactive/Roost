// Command roost is a self-hosted social media scheduler.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/kohanmathers/roost/internal/app"
	"github.com/kohanmathers/roost/internal/config"
	"github.com/kohanmathers/roost/internal/server"
	"github.com/kohanmathers/roost/web"
)

var version = "dev"

const usage = `Roost, a self-hosted social media scheduler.

  roost serve [--config config.yml] [--dev]   start the server
  roost init  [--config config.yml]           write a starter config
  roost version
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "roost:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cmd := "serve"
	if len(args) > 0 && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	def := os.Getenv("ROOST_CONFIG")
	if def == "" {
		def = "config.yml"
	}
	fl := flag.NewFlagSet(cmd, flag.ExitOnError)
	path := fl.String("config", def, "config file")
	dev := fl.Bool("dev", false, "read web/ from disk on every request")
	fl.Parse(args)
	switch cmd {
	case "version":
		fmt.Println(version)
		return nil
	case "init":
		f, err := os.OpenFile(*path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.Write(config.Starter)
		return err
	case "serve":
		return serve(*path, *dev)
	}
	fmt.Print(usage)
	return fmt.Errorf("unknown command %q", cmd)
}

func serve(path string, dev bool) error {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	a, err := app.New(cfg)
	if err != nil {
		return err
	}
	defer a.DB.Close()
	var files fs.FS = web.FS
	if dev {
		files = os.DirFS("web")
	}
	s, err := server.New(a, files, dev, version)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{Addr: cfg.Listen, Handler: s, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	bg := make(chan struct{})
	go func() { a.Run(ctx); close(bg) }()
	fail := make(chan error, 1)
	go func() { fail <- srv.Serve(ln) }()
	slog.Info("Roost is running", "url", cfg.URL, "listen", cfg.Listen, "version", version)
	select {
	case err := <-fail:
		return err
	case <-ctx.Done():
	}
	stop()
	slog.Info("shutting down, finishing posts in progress")
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	<-bg
	return nil
}
