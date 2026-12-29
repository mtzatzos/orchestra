// Package app connects the parts of orc.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mtzatzos/orchestra/internal/api"
	"github.com/mtzatzos/orchestra/internal/config"
	"github.com/mtzatzos/orchestra/internal/gitx"
	"github.com/mtzatzos/orchestra/internal/loop"
	"github.com/mtzatzos/orchestra/internal/mailbox"
	"github.com/mtzatzos/orchestra/internal/runtime/rex"
	"github.com/mtzatzos/orchestra/internal/store"
	"github.com/mtzatzos/orchestra/internal/worker/claudecode"
	"github.com/mtzatzos/orchestra/internal/workflow"
	"github.com/mtzatzos/orchestra/web"
)

// Serve runs the API, the loop and the web UI until ctx ends.
func Serve(ctx context.Context, cfg config.Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	worker := claudecode.New(cfg.Worker.ClaudeCode.Bin)
	mode := cfg.Worker.ClaudeCode.DefaultPermissionMode
	if modes := worker.PermissionModes(); !slices.Contains(modes, mode) {
		return fmt.Errorf("default_permission_mode: unknown mode %q; use one of %s", mode, strings.Join(modes, ", "))
	}
	if err := os.MkdirAll(filepath.Join(cfg.Home, "logs"), 0o700); err != nil {
		return err
	}
	unlock, err := lock(filepath.Join(cfg.Home, "orc.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	logFile, err := os.OpenFile(filepath.Join(cfg.Home, "logs", "orc.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.MultiWriter(os.Stderr, logFile), nil)))

	db, err := store.Open(filepath.Join(cfg.Home, "orchestra.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	runtime := rex.New(cfg.Rex.Bin, cfg.Rex.Session, cfg.Rex.CommandTimeout)
	projects, err := db.Projects(ctx)
	if err != nil {
		return err
	}
	for _, p := range projects {
		// Projects of the first version of orc have a pattern that hides the workflows.
		if err := gitx.Exclude(ctx, p.RepoPath, mailbox.Replaced, mailbox.Exclude...); err != nil {
			slog.Warn("cannot update the git exclude file", "project", p.Name, "error", err)
		}
	}
	workflows := workflow.Library{UserDir: cfg.Workflows.Dir, Defaults: workflow.Defaults{Model: cfg.DefaultModel, PermissionMode: mode,
		ConductorModel: cfg.Conductor.Model, MaxRevisions: cfg.Conductor.MaxRevisions}}
	server := api.New(db, runtime, workflows, web.Files())
	control := loop.New(loop.Config{
		Tick: cfg.TickInterval, MaxConcurrency: cfg.MaxConcurrency, IdleTimeout: cfg.IdleTimeout,
		WorktreeDir: filepath.Join(cfg.Home, "worktrees"), PermissionMode: mode,
		MaxFileSize: int64(cfg.Artifacts.MaxFileSize),
	}, db, runtime, worker, server.PublishStatus)

	listener, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	httpServer := &http.Server{
		Handler:           server.Handler(control),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 10 * time.Second,
	}
	loopDone := make(chan struct{})
	go func() { defer close(loopDone); control.Run(ctx) }()
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpServer.Serve(listener) }()
	slog.Info("orc is ready", "url", "http://"+listener.Addr().String(), "home", cfg.Home)

	select {
	case err = <-serveErr:
	case <-ctx.Done():
	case <-server.StopRequested():
	}
	slog.Info("orc stops; the agents continue in Rex")
	stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = errors.Join(err, httpServer.Shutdown(shutdown))
	<-loopDone
	return err
}

// lock makes sure that only one orc controls a home directory. The system
// releases the lock when the process ends.
func lock(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another orc uses %s", filepath.Dir(path))
	}
	return func() { f.Close() }, nil
}

// Doctor checks the programs that orc needs, and writes one line for each check.
func Doctor(ctx context.Context, cfg config.Config, w io.Writer) error {
	failed := false
	check := func(name string, detail string, err error) {
		if err != nil {
			failed = true
			fmt.Fprintf(w, "FAIL  %-12s %s\n", name, err)
			return
		}
		fmt.Fprintf(w, "ok    %-12s %s\n", name, detail)
	}
	for _, p := range [][2]string{{"git", "git"}, {"claude", cfg.Worker.ClaudeCode.Bin}, {"rex", cfg.Rex.Bin}} {
		path, err := exec.LookPath(p[1])
		check(p[0], path, err)
	}
	check("rex server", "reachable", rex.New(cfg.Rex.Bin, cfg.Rex.Session, cfg.Rex.CommandTimeout).Ping(ctx))
	check("config", cfg.Home, cfg.Validate())
	if failed {
		return errors.New("one or more checks failed")
	}
	return nil
}
