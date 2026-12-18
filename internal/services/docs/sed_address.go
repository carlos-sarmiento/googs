package docs

import (
	"sort"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/docsedit"
	"github.com/carlos-sarmiento/googs/internal/docssed"
)

func supportedSedCommand(e docssed.Expression) bool {
	if e.Address == nil {
		return e.Command == docssed.CommandSubstitute
	}
	return e.Pattern == "" && (e.Command == docssed.CommandDelete || e.Command == docssed.CommandInsert || e.Command == docssed.CommandAppend)
}

func addressedRequests(l loaded, e docssed.Expression) ([]*api.Request, int, error) {
	var elements []docssed.AddressElement
	for _, b := range l.segment.Blocks {
		kind := docssed.AddressElementKind(b.Kind)
		if b.Kind == docssed.DocumentBlockSectionBreak {
			continue
		}
		if b.Kind == docssed.DocumentBlockTableOfContents {
			kind = docssed.AddressTOC
		}
		elements = append(elements, docssed.AddressElement{Number: len(elements) + 1, Kind: kind, StartIndex: b.StartIndex, EndIndex: b.EndIndex})
	}
	targets, err := docssed.ResolveAddress(e.Address, elements)
	if err != nil {
		return nil, 0, invalid(err.Error())
	}
	var mutations []docssed.AddressMutation
	switch e.Command {
	case docssed.CommandDelete:
		mutations = docssed.PlanAddressedDelete(elements, targets)
	case docssed.CommandInsert:
		mutations = docssed.PlanAddressedInsert(targets, e.Replacement)
	case docssed.CommandAppend:
		mutations = docssed.PlanAddressedAppend(targets, e.Replacement)
	}
	sort.Slice(mutations, func(i, j int) bool { return mutations[i].StartIndex > mutations[j].StartIndex })
	var requests []*api.Request
	for _, m := range mutations {
		if m.EndIndex > m.StartIndex {
			requests = append(requests, docsedit.BuildDeleteRequest(docsedit.Range{Start: m.StartIndex, End: m.EndIndex}, l.id))
		}
		if m.InsertText != "" {
			requests = append(requests, docsedit.BuildInsertRequest(m.InsertText, m.StartIndex, l.id))
		}
	}
	return requests, len(mutations), nil
}
