package main

import (
	"encoding/json"
	"errors"
	"flag"
	"os"

	"github.com/carlos-sarmiento/googs/internal/parity"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/services"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

var (
	errUnexpectedCoverageArgs = errors.New("unexpected coverage arguments")
	errParityIncomplete       = errors.New("native parity incomplete; see coverage gaps")
)

func coverage(args []string) error {
	f := flag.NewFlagSet("coverage", flag.ContinueOnError)
	inventory := f.String("inventory", "testdata/parity-evidence/operation-inventory.json", "captured upstream operation inventory")
	reviewPath := f.String("reviews", "testdata/parity-evidence/parity-reviews.json", "reviewed field mappings and test evidence")
	check := f.Bool("check", false, "fail unless every source operation is qualified")
	if err := f.Parse(args); err != nil {
		return wrap(err)
	}
	if f.NArg() != 0 {
		return errUnexpectedCoverageArgs
	}
	data, err := os.ReadFile(*inventory)
	if err != nil {
		return wrap(err)
	}
	var inv parity.Inventory
	// Source capture contains additional provenance and CLI metadata.
	if err = json.Unmarshal(data, &inv); err != nil {
		return wrap(err)
	}
	data, err = os.ReadFile(*reviewPath)
	if err != nil {
		return wrap(err)
	}
	var reviews map[string]parity.Review
	if err = strictjson.Decode(data, &reviews); err != nil {
		return wrap(err)
	}
	if err = parity.ValidateEvidence(".", reviews); err != nil {
		return wrap(err)
	}
	r := registry.New()
	if err = services.Register(r, nil, nil); err != nil {
		return wrap(err)
	}
	report, err := parity.Analyze(inv, r, reviews)
	if err != nil {
		return wrap(err)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err = enc.Encode(report); err != nil {
		return wrap(err)
	}
	if *check && !report.ReleaseReady {
		return errParityIncomplete
	}
	return nil
}
