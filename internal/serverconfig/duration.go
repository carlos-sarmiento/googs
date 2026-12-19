package serverconfig

import (
	"errors"
	"math"
	"regexp"
	"strconv"
	"time"

	"go.yaml.in/yaml/v3"
)

// durationPattern is the grammar: exactly one non-negative integer
// and one unit. time.ParseDuration is deliberately not used: it accepts
// fractions, signs and compound values such as "1h30m", and has no "d".
var durationPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)(ms|s|m|h|d)$`)

var durationUnits = map[string]time.Duration{
	"ms": time.Millisecond,
	"s":  time.Second,
	"m":  time.Minute,
	"h":  time.Hour,
	"d":  24 * time.Hour,
}

var errDurationTooLarge = errors.New("duration is too large")

var errDuration = errors.New(`a duration is one non-negative integer and one unit (ms, s, m, h, d), for example "30s"`)

// ParseDuration parses a duration string such as "500ms", "30s",
// "5m", "48h" or "14d". "d" is exactly 24 hours.
func ParseDuration(value string) (time.Duration, error) {
	match := durationPattern.FindStringSubmatch(value)
	if match == nil {
		return 0, errDuration
	}
	n, err := strconv.ParseInt(match[1], 10, 64)

	unit := durationUnits[match[2]]
	if err != nil || n > math.MaxInt64/int64(unit) {
		return 0, errDurationTooLarge
	}

	return time.Duration(n) * unit, nil
}

// Duration is a configuration duration written as a string.
type Duration time.Duration

// D returns the duration as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// UnmarshalYAML accepts only a YAML string in the grammar; a bare
// number such as 5 is rejected.
func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode || node.ShortTag() != "!!str" {
		return errDuration
	}

	parsed, err := ParseDuration(node.Value)
	if err != nil {
		return err
	}
	*d = Duration(parsed)

	return nil
}
