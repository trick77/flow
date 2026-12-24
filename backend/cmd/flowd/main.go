// Command flowd is the supervisor daemon inside the sandbox's system container (one for all projects). The server
// pushes the binary matching the sandbox's architecture into it. Multi-call: "flowd host" is a session host, started
// by flowd as a transient systemd unit; "flowd term" a terminal, "flowd job" a job's runner (a repository's setup
// script), "flowd git-credential" git's credential helper for github.com (asks flowd for the token), "flowd mcp" the
// flow tool server each agent starts (MCP over stdio), "flowd land" the agent's command that merges a pull request in
// its turn.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/trick77/ship/kit/logging"
	"github.com/trick77/ship/kit/run"
	"github.com/trick77/ship/kit/version"

	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/land"
	"github.com/trick77/flow/internal/mcp"
	"github.com/trick77/flow/internal/redact"
	"github.com/trick77/flow/internal/supervisor"
	"github.com/trick77/flow/internal/terminals/term"
)

func main() {
	// git's credential helper first: its stdout belongs to git's protocol, nothing else may write there.
	if len(os.Args) > 1 && os.Args[1] == "git-credential" {
		os.Exit(supervisor.RunGitCredential(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	// The MCP server likewise: its stdout belongs to JSON-RPC, so logging.Setup must not run.
	if len(os.Args) > 1 && os.Args[1] == "mcp" {
		os.Exit(mcp.Run(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	// An agent reads what it prints: plain lines, no log.
	if len(os.Args) > 1 && os.Args[1] == "land" {
		ctx, stop := run.Context(context.Background())
		code := land.Run(ctx, os.Args[2:], os.Stdout)
		stop()
		os.Exit(code)
	}
	if err := start(); err != nil {
		slog.Error("fatal", logging.Err(err))
		os.Exit(1)
	}
}

func start() error {
	// First at the default level: the error of a bad BACKEND_LOG_LEVEL is a line of this log too.
	o := logging.Options{LevelVar: "BACKEND_LOG_LEVEL", Format: logging.ECS, Service: "flowd", Redact: redact.String}
	if _, err := logging.Setup(o); err != nil {
		return err
	}
	o.Level = os.Getenv("BACKEND_LOG_LEVEL")
	if _, err := logging.Setup(o); err != nil {
		return err
	}
	ctx, stop := run.Context(context.Background())
	defer stop()
	if len(os.Args) > 1 && os.Args[1] == "host" {
		return host.Run(ctx, os.Args[2:], version.String(), slog.Default())
	}
	if len(os.Args) > 1 && os.Args[1] == "term" {
		return term.Run(ctx, os.Args[2:], slog.Default())
	}
	if len(os.Args) > 1 && os.Args[1] == "job" {
		return supervisor.RunJob(ctx, os.Args[2:], slog.Default())
	}
	if len(os.Args) > 1 {
		// Never the supervisor by accident (flowd.service runs it without arguments): a mistyped or newer subcommand
		// (an older flowd asked for one it lacks) must fail as that, not try to become a second flowd.
		return fmt.Errorf("flowd: unknown subcommand %q", os.Args[1])
	}
	return supervisor.Run(ctx, slog.Default(), version.String())
}
