package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
)

// The companion is a compatibility entrypoint for the common Nebartva client.
// It owns no descriptor parsing, hashing, chunking, signing or retry policy.
func transfer(args []string) error {
	if len(args) > 0 && args[0] == "context" {
		return transferContext(args[1:])
	}
	if len(args) == 0 || (args[0] != "download" && args[0] != "upload") {
		return errors.New("usage: googs transfer upload|download [nebartva-http transfer flags]")
	}
	helper := "nebartva-http"
	forwarded := []string{args[0]}
	for index := 1; index < len(args); index++ {
		value := args[index]
		if value == "--http-helper" {
			index++
			if index >= len(args) || args[index] == "" {
				return errors.New("http-helper requires an executable path")
			}
			helper = args[index]
			continue
		}
		if strings.HasPrefix(value, "--http-helper=") {
			helper = strings.TrimPrefix(value, "--http-helper=")
			if helper == "" {
				return errors.New("http-helper requires an executable path")
			}
			continue
		}
		forwarded = append(forwarded, value)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	command := exec.CommandContext(ctx, helper, forwarded...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	return command.Run()
}
