package main

import (
	"os"

	"github.com/carlos-sarmiento/googs/internal/cmd"
	_ "github.com/carlos-sarmiento/googs/internal/tzembed"
)

func main() {
	if err := cmd.ExecuteRemote(os.Args[1:]); err != nil {
		os.Exit(cmd.ExitCode(err))
	}
}
