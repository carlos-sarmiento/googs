package docs

import (
	"strings"
)

// headingMap maps SEDMAT heading values to Google Docs named styles.
var headingMap = map[string]string{
	"t": "TITLE",
	"s": "SUBTITLE",
	"1": "HEADING_1",
	"2": "HEADING_2",
	"3": "HEADING_3",
	"4": "HEADING_4",
	"5": "HEADING_5",
	"6": "HEADING_6",
	"0": "NORMAL_TEXT",
}

// resolveHeading converts SEDMAT heading shorthand to Google Docs named style.
func resolveHeading(h string) string {
	if mapped, ok := headingMap[h]; ok {
		return mapped
	}

	return h
}

// alignMap maps SEDMAT alignment values to Google Docs alignment constants.
var alignMap = map[string]string{
	"left":    "START",
	"center":  "CENTER",
	"right":   "END",
	"justify": "JUSTIFIED",
}

// resolveAlign converts SEDMAT alignment shorthand to Google Docs alignment.
func resolveAlign(a string) string {
	if mapped, ok := alignMap[strings.ToLower(a)]; ok {
		return mapped
	}

	return a
}
