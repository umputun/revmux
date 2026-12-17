package main

import (
	"context"
	"fmt"
	"net"
	"path/filepath"

	"github.com/umputun/revmux/app/archive"
	"github.com/umputun/revmux/app/task"
	"github.com/umputun/revmux/app/ui"
	"github.com/umputun/revmux/app/web"
)

// webCmd is the `revmux web` subcommand. It only records the selection: go-flags calls Execute from
// inside parseArgs, before the injected writers exist, so the server is started by run.
type webCmd struct {
	opts *options
}

type webAddress struct {
	URL string `json:"url"`
}

// Execute records that the web command was selected.
func (c *webCmd) Execute([]string) error { //nolint:unparam // the signature is flags.Commander's
	c.opts.showWeb = true
	return nil
}

// serveWeb shows the round named by --task and --run on loopback until ctx is canceled or nobody needs
// the page any more. The address is printed once the port is bound, so whoever reads it can open it.
// It carries the key to the page, so it goes nowhere but stdout.
func (o runOpts) serveWeb(ctx context.Context) error {
	if o.opts.WebIdle <= 0 {
		return fmt.Errorf("--web-idle must be more than zero, got %s", o.opts.WebIdle)
	}
	rc, err := o.opts.viewContext()
	if err != nil {
		return err
	}
	round, err := archive.OpenReader(task.Round{TasksDir: o.opts.TasksDir, Task: o.opts.Task, Run: o.opts.Run})
	if err != nil {
		return fmt.Errorf("open round: %w", err)
	}
	defer round.Close()

	srv, err := web.New(web.Config{
		Round: round, Task: o.opts.Task, Run: o.opts.Run, Roots: o.displayRoots(), Idle: o.opts.WebIdle,
		Inputs: func() ([]ui.InputDocument, error) {
			now, ctxErr := o.opts.viewContext()
			if ctxErr != nil {
				return nil, ctxErr
			}
			snap := newInputSnapshotter()
			snap.within = filepath.Dir(rc.InputDir)
			return snap.load(now), nil
		},
	})
	if err != nil {
		return fmt.Errorf("prepare web page: %w", err)
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	if err := o.writeJSON(webAddress{URL: "http://" + ln.Addr().String() + srv.Path()}, "web address"); err != nil {
		_ = ln.Close()
		return err
	}
	if err := srv.Run(ctx, ln); err != nil {
		return fmt.Errorf("web page: %w", err)
	}
	return nil
}
