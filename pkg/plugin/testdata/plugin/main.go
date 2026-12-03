// Command plugin is a complete out-of-process provider: the reference host, a real Unix
// socket, a real process.
//
// It lives under testdata so it is never built into the service, but it is written as what it
// is — the smallest correct plugin — so an author writing a provider in Go can copy this file
// and change only the implementation. pkg/plugin's tests build it and hold it to the same
// conformance suite the in-process reference host must pass.
//
// Usage:
//
//	plugin -socket /run/my-plugin.sock          # serve the reference catalogue
//	plugin -socket /run/my-plugin.sock -mode hang    # accept, never answer anything
//	plugin -socket /run/my-plugin.sock -mode stall   # answer describe/health, then wedge
//
// "ready" is printed to stdout once the socket is listening, so a supervisor can tell startup
// from a hang without guessing.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"

	"llm-catalog/pkg/plugin"
	"llm-catalog/pkg/provider"
)

func main() {
	socketPath := flag.String("socket", "", "path of the Unix socket to create and serve on")
	mode := flag.String("mode", "serve", `how to behave: "serve", "hang" (never answer), or "stall" (answer describe/health, then block)`)
	flag.Parse()

	if *socketPath == "" {
		fmt.Fprintln(os.Stderr, "plugin: -socket is required")
		os.Exit(2)
	}
	if err := run(*socketPath, *mode); err != nil {
		fmt.Fprintf(os.Stderr, "plugin: %v\n", err)
		os.Exit(1)
	}
}

// run owns the listener and the process lifetime.
//
// The signal context means a supervisor that sends SIGINT or SIGTERM gets an orderly shutdown
// (Serve returns after closing the listener and its connections) rather than a dirty kill.
func run(socketPath, mode string) error {
	// A stale socket file from a previous run would make Listen fail; removing it is what every
	// socket-serving daemon does and is safe because the path is ours by configuration.
	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove stale socket %s: %w", socketPath, err)
	}

	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", socketPath, err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fmt.Println("ready")

	switch mode {
	case "serve":
		if err := plugin.Serve(ctx, ln, plugin.ReferenceProvider{}); err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	case "hang":
		// Accept and never reply: the shape of a provider whose protocol loop has died while the
		// process is still alive. Nothing here is a plugin.Serve behaviour — it is the absence of
		// one, which is exactly what a caller must survive.
		acceptAndHold(ctx, ln)
		return nil
	case "stall":
		// Answer the manifest and health, then block every other call until the process is asked
		// to stop: the shape of a provider that starts fine and wedges on real work.
		if err := plugin.Serve(ctx, ln, stallingProvider{}); err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	default:
		_ = ln.Close()
		return fmt.Errorf("unknown -mode %q, want serve, hang or stall", mode)
	}
}

// acceptAndHold accepts connections and reads them without ever answering.
func acceptAndHold(ctx context.Context, ln net.Listener) {
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = ln.Close()
		case <-done:
		}
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			// Reads until the caller gives up and closes its end.
			_, _ = io.Copy(io.Discard, conn)
		}()
	}
}

// stallingProvider embeds the reference implementation and blocks on every capability call.
type stallingProvider struct {
	plugin.ReferenceProvider
}

func (stallingProvider) Search(ctx context.Context, _ provider.Query) ([]provider.Candidate, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (stallingProvider) Details(ctx context.Context, _ provider.Ref) (*provider.Record, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (stallingProvider) Availability(ctx context.Context, _ provider.Ref) ([]provider.Availability, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (stallingProvider) Artwork(ctx context.Context, _ provider.Ref) ([]provider.Artwork, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
