package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"

	"github.com/carlos-sarmiento/googs/internal/services/docs"
)

// Compute parser-defined embedded image roles locally. File bytes never enter
// MCP; output contains target selectors, symbolic roles and normalized digests.
func transferContext(args []string) error {
	flags := flag.NewFlagSet("googs transfer context", flag.ContinueOnError)
	operation := flags.String("operation", "", "native Docs operation ID")
	arguments := flags.String("arguments", "", "JSON file with exact native consumer arguments")
	source := flags.String("source", "", "local Markdown or sed source file, optional for inline arguments")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *operation == "" || *arguments == "" {
		return errors.New("operation and arguments are required")
	}
	raw, err := readTransferContextFile(*arguments, 1<<20)
	if err != nil {
		return err
	}
	var content []byte
	if *source != "" {
		content, err = readTransferContextFile(*source, 16<<20)
		if err != nil {
			return err
		}
	}
	contexts, err := docs.EmbeddedUploadContexts(*operation, raw, content)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(contexts)
}
func readTransferContextFile(path string, maximum int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open local transfer context input")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maximum {
		return nil, errors.New("transfer context input must be a bounded regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, maximum+1))
	if err != nil || int64(len(data)) > maximum {
		return nil, errors.New("cannot read bounded transfer context input")
	}
	return data, nil
}
