package main

import (
	"os"

	"github.com/carlos-sarmiento/googs/internal/cmd"
	_ "github.com/carlos-sarmiento/googs/internal/tzembed" // Embed IANA timezone database for Windows support
)

func main() {
	if err := cmd.Execute(os.Args[1:]); err != nil {
		os.Exit(cmd.ExitCode(err))
	}
}
