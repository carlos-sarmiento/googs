package cmd

import "github.com/carlos-sarmiento/googs/internal/docssed"

var (
	parseBraceExpr        = docssed.ParseBraceExpression
	mergeBraceSpans       = docssed.MergeBraceSpans
	hasBraceFormatting    = docssed.HasBraceFormatting
	braceExprHasAnyFormat = docssed.BraceExpressionHasAnyFormat
)
