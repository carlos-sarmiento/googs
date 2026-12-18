package cmd

import (
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
)

func mcpCalendarCalendarsTool() mcpToolSpec {
	return mcpToolSpec{
		Name: "calendar_calendars", Service: "calendar", Risk: mcpRiskRead,
		Description: "List subscribed Google calendars, including hidden calendars. Fetch all pages for complete coverage; page failures are errors, never partial success.",
		Options:     []mcp.ToolOption{mcp.WithBoolean("all_pages", mcp.Description("Fetch the complete bounded calendar list"), mcp.DefaultBool(false))},
		BuildArgs: func(req mcp.CallToolRequest) ([]string, error) {
			values := req.GetArguments()
			for key := range values {
				if key != "all_pages" {
					return nil, usage("unknown calendar-list argument")
				}
			}
			args := []string{"calendar", "calendars", "--include-hidden"}
			if raw, present := values["all_pages"]; present {
				all, ok := raw.(bool)
				if !ok {
					return nil, usage("all_pages must be a boolean")
				}
				if all {
					args = append(args, "--all-pages")
				}
			}
			return args, nil
		},
	}
}

func mcpMapsDirectionsTool() mcpToolSpec {
	return mcpToolSpec{
		Name: "maps_directions", Service: "maps", Risk: mcpRiskRead,
		Description: "Get nominal driving directions and duration between two locations. Does not predict future traffic.",
		Options: []mcp.ToolOption{
			mcp.WithString("origin", mcp.Description("Origin address or coordinates, at most 600 characters"), mcp.Required(), mcp.MinLength(1), mcp.MaxLength(600)),
			mcp.WithString("destination", mcp.Description("Destination address or coordinates, at most 600 characters"), mcp.Required(), mcp.MinLength(1), mcp.MaxLength(600)),
			mcp.WithString("mode", mcp.Description("Only driving is supported"), mcp.Enum("driving"), mcp.DefaultString("driving")),
		},
		BuildArgs: func(req mcp.CallToolRequest) ([]string, error) {
			values := req.GetArguments()
			for key := range values {
				if key != "origin" && key != "destination" && key != "mode" {
					return nil, usage("unknown directions argument")
				}
			}
			locations := make([]string, 0, 2)
			for _, key := range []string{"origin", "destination"} {
				value, ok := values[key].(string)
				value = strings.TrimSpace(value)
				if !ok || value == "" || len([]rune(value)) > 600 || strings.ContainsAny(value, "\x00\r\n") {
					return nil, usage("origin and destination must be bounded nonempty location strings")
				}
				locations = append(locations, value)
			}
			if mode, present := values["mode"]; present {
				if mode != "driving" {
					return nil, usage("mode must be driving")
				}
			}
			return []string{"maps", "directions", "--origin=" + locations[0], "--destination=" + locations[1], "--mode=driving"}, nil
		},
	}
}
