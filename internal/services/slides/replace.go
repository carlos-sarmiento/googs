package slides

import "google.golang.org/api/slides/v1"

func slidesShapeTextContentByObjectID(pres *slides.Presentation, objectID string) (*slides.TextContent, bool, bool) {
	if pres == nil {
		return nil, false, false
	}

	for _, page := range pres.Slides {
		if page == nil {
			continue
		}

		for _, el := range page.PageElements {
			text, found, hasShapeText := slidesShapeTextByPageElement(el, objectID)
			if found {
				return text, true, hasShapeText
			}
		}
	}

	return nil, false, false
}

func slidesShapeTextByPageElement(el *slides.PageElement, objectID string) (*slides.TextContent, bool, bool) {
	if el == nil {
		return nil, false, false
	}

	if el.ObjectId == objectID {
		if el.Shape == nil || el.Shape.Text == nil {
			return nil, true, false
		}

		return el.Shape.Text, true, true
	}

	if el.ElementGroup != nil {
		for _, child := range el.ElementGroup.Children {
			text, found, hasShapeText := slidesShapeTextByPageElement(child, objectID)
			if found {
				return text, true, hasShapeText
			}
		}
	}

	return nil, false, false
}
