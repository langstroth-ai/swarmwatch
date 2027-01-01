package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/langstroth-ai/swarmwatch/internal/ingest"
)

type recordOpts struct{ out, grpc, http string }

func (o *recordOpts) flags() *flag.FlagSet {
	fs := newFlagSet("record")
	fs.StringVar(&o.out, "o", "capture.jsonl", "fixture file to append to")
	fs.StringVar(&o.grpc, "grpc", "127.0.0.1:4317", "OTLP/gRPC listen address (empty disables)")
	fs.StringVar(&o.http, "http", "127.0.0.1:4318", "OTLP/HTTP listen address (empty disables)")
	return fs
}

func runRecord(ctx context.Context, args []string, stdout io.Writer) error {
	var o recordOpts
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usagef("record", "unexpected argument %q", fs.Arg(0))
	}
	out, grpcAddr, httpAddr := &o.out, &o.grpc, &o.http
	f, err := os.OpenFile(*out, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()

	// Raw capture is unredacted by design: it is a developer tool for making
	// fixtures. Sanitise with 'go run ./tools/sanitize' before committing.
	r := ingest.New(ingest.Config{GRPCAddr: *grpcAddr, HTTPAddr: *httpAddr}, ingest.NewRecorder(f), slog.Default())
	if err := r.Start(); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "recording OTLP on %v to %s (Ctrl-C to stop)\n", r.Addrs(), *out)
	<-ctx.Done()
	r.Shutdown(context.Background())
	return nil
}
