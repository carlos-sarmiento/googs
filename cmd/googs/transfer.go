package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/carlos-sarmiento/googs/internal/transferclient"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func transfer(args []string) error {
	if len(args) == 0 || (args[0] != "download" && args[0] != "upload") {
		return errors.New("usage: googs transfer download|upload --metadata FILE --file PATH [--resume-from PATH]")
	}
	flags := flag.NewFlagSet("transfer "+args[0], flag.ContinueOnError)
	metadata := flags.String("metadata", "", "transfer metadata JSON returned by MCP")
	file := flags.String("file", "", "local destination for download or source for upload")
	overwrite := flags.Bool("overwrite", false, "atomically replace an existing local download after verification")
	resume := flags.String("resume-from", "", "partial local download from an earlier attempt")
	helper := flags.String("http-helper", "nebartva-http", "path to the installed Nebartva HTTP signer")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || *metadata == "" || *file == "" {
		return errors.New("metadata and file paths are required")
	}
	if args[0] == "upload" && *overwrite {
		return errors.New("overwrite is only for downloads")
	}
	if args[0] == "upload" && *resume != "" {
		return errors.New("resume-from is only for downloads; uploads automatically replay chunks")
	}
	data, err := os.ReadFile(*metadata)
	if err != nil {
		return err
	}
	var m transfers.Metadata
	if err = json.Unmarshal(data, &m); err != nil {
		return err
	}
	signalCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(signalCtx, 30*time.Minute)
	defer cancel()
	client := transferclient.Client{Sender: transferclient.Helper{Path: *helper, Stderr: os.Stderr}, Overwrite: *overwrite}
	if args[0] == "download" {
		err = client.Download(ctx, m, *file, *resume)
	} else {
		err = client.Upload(ctx, m, *file)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Verified %s: %d bytes, SHA-256 %s\n", args[0], m.Size, m.SHA256)
	return nil
}
