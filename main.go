package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"syscall"

	"okbraincc/internal/backup"
	"okbraincc/internal/clients"
	"okbraincc/internal/config"
	"okbraincc/internal/control"
	"okbraincc/internal/localai"
	"okbraincc/internal/maintenance"
)

//go:embed Resources/WebUI
var web embed.FS

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		var status interface{ ExitCode() int }
		if errors.As(err, &status) && status.ExitCode() > 0 {
			os.Exit(status.ExitCode())
		}
		os.Exit(1)
	}
}

func run(args []string) (err error) {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	_, source, _, _ := runtime.Caller(0)
	cfg, err := config.Resolve(args, executable, filepath.Dir(source))
	if err != nil {
		return err
	}
	cmd := args
	for len(cmd) > 0 && (cmd[0] == "--dev" || cmd[0] == "--prod") {
		cmd = cmd[1:]
	}
	if len(cmd) > 0 && cmd[0] == "local-ai" {
		if err := localai.CLI(cfg, cmd[1:]); err != nil {
			return fmt.Errorf("Local AI: %w", err)
		}
		return nil
	}

	syscall.Umask(0077)
	signal.Ignore(syscall.SIGPIPE)
	ctx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stopSignals()
	var menu *control.Menu
	if slices.Contains(args, "--menu") {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		menu = control.Connect(ctx, cancel, os.Stdin, os.Stdout)
		menu.Send(map[string]string{"app": cfg.AppName()})
		defer func() {
			if err != nil {
				menu.Send(map[string]string{"error": err.Error()})
			}
		}()
	}
	port, err := cfg.Port(args)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return fmt.Errorf("OkBrainCC web server error: %w", err)
	}
	defer listener.Close()
	port = listener.Addr().(*net.TCPAddr).Port
	release, err := cfg.OpenPreferences()
	if err != nil {
		return err
	}
	defer release()
	if ctx.Err() != nil {
		return nil
	}
	assets, err := fs.Sub(web, "Resources/WebUI")
	if err != nil {
		return err
	}
	s := control.New(cfg, control.Services{
		Backup: backup.New(cfg), Maintenance: maintenance.New(cfg),
		Clients: clients.New(cfg), LocalAI: localai.New(cfg),
	}, assets, port, menu)
	return s.Run(ctx, listener, func() {
		if menu != nil {
			menu.Send(map[string]string{"url": s.URL()})
			return
		}
		if slices.Contains(args, "--print-url") {
			fmt.Printf("OKBRAINCC_URL=%s\n", s.URL())
		}
		if slices.Contains(args, "--open-ui") && !cfg.Mock {
			go exec.CommandContext(ctx, "/usr/bin/open", s.URL()).Run()
		}
	})
}
