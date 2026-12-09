package protocol

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// MCPElicitation preserves the runtime's original request for human review.
// Native application and exact browser-origin approvals use the same owner review.
type MCPElicitation struct {
	ThreadID        string          `json:"threadId"`
	TurnID          string          `json:"turnId"`
	ServerName      string          `json:"serverName"`
	Mode            string          `json:"mode"`
	Message         string          `json:"message"`
	RequestedSchema json.RawMessage `json:"requestedSchema"`
	Meta            struct {
		Kind       string `json:"codex_approval_kind"`
		Connector  string `json:"connector_id"`
		ToolName   string `json:"tool_name"`
		Origin     string `json:"origin"`
		ToolParams struct {
			App string `json:"app"`
		} `json:"tool_params"`
		Persist []string `json:"persist"`
	} `json:"_meta"`
}

func ParseMCPElicitation(raw json.RawMessage) (MCPElicitation, error) {
	var p MCPElicitation
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, err
	}
	if p.ThreadID == "" || p.TurnID == "" || p.ServerName == "" || p.Message == "" || p.Mode != "form" || p.Meta.Kind != "mcp_tool_call" {
		return p, fmt.Errorf("unsupported MCP elicitation")
	}
	switch p.Meta.Connector {
	case "computer-use":
		// Native CUA includes tool_name as provenance (for example get_app_state).
		// The approval subject remains the exact app; browser origins are separate.
		if strings.TrimSpace(p.Meta.ToolParams.App) == "" || p.Meta.Origin != "" {
			return p, fmt.Errorf("unsupported native application approval")
		}
	case "browser-use":
		if p.Meta.ToolName != "access_browser_origin" || p.Meta.ToolParams.App != "" || !validBrowserOrigin(p.Meta.Origin) || len(p.Meta.Persist) != 0 {
			return p, fmt.Errorf("unsupported browser-origin approval")
		}
	default:
		return p, fmt.Errorf("unsupported MCP approval connector")
	}
	var schema struct {
		Type       string                     `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if err := json.Unmarshal(p.RequestedSchema, &schema); err != nil || schema.Type != "object" || schema.Properties == nil || len(schema.Properties) != 0 || len(schema.Required) != 0 {
		return p, fmt.Errorf("unsupported MCP approval schema")
	}
	return p, nil
}

func validBrowserOrigin(origin string) bool {
	u, err := url.Parse(origin)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" &&
		u.User == nil && u.Opaque == "" && u.Path == "" && u.RawPath == "" && u.RawQuery == "" &&
		!u.ForceQuery && u.Fragment == "" && u.Host != "" && !strings.HasSuffix(u.Host, ":") &&
		u.String() == origin && strings.ToLower(u.Host) == u.Host &&
		!(u.Scheme == "http" && u.Port() == "80") && !(u.Scheme == "https" && u.Port() == "443")
}

// SubjectKey keeps application IDs and Web origins in distinct grant namespaces.
func (p MCPElicitation) SubjectKey() string {
	if p.Meta.Connector == "browser-use" {
		return "origin:" + p.Meta.Origin
	}
	return "app:" + p.Meta.ToolParams.App
}

func (p MCPElicitation) Resource() string {
	if p.Meta.Connector == "browser-use" {
		return p.Meta.Origin
	}
	return p.Meta.ToolParams.App
}

// ElicitationResponse maps only an explicit human choice. Persistence remains
// owned by the original MCP runtime; a deferred grant delivers this choice once.
func ElicitationResponse(raw json.RawMessage, choice string) (json.RawMessage, error) {
	p, err := ParseMCPElicitation(raw)
	if err != nil {
		return nil, err
	}
	switch choice {
	case "decline", "cancel":
		return json.Marshal(map[string]any{"action": choice})
	case "once":
		return json.Marshal(map[string]any{"action": "accept", "content": map[string]any{}})
	case "session", "always":
		if p.Meta.Connector == "browser-use" {
			break
		}
		for _, scope := range p.Meta.Persist {
			if scope == choice {
				return json.Marshal(map[string]any{"action": "accept", "content": map[string]any{}, "_meta": map[string]any{"persist": choice}})
			}
		}
	}
	return nil, fmt.Errorf("approval choice is not offered by this request")
}
