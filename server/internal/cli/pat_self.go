package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"
)

type PATIdentity struct {
	TokenID     uuid.UUID `json:"token_id"`
	UserID      uuid.UUID `json:"user_id"`
	WorkspaceID uuid.UUID `json:"workspace_id"`
}

// CurrentPAT never forwards the credential to a redirect or returns a URL,
// response body or transport error to the caller, even in debug mode.
func (c *APIClient) CurrentPAT(ctx context.Context) (PATIdentity, error) {
	unavailable := errors.New("current PAT unavailable: check server version, credential and workspace membership")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/api/me/pat", nil)
	if err != nil {
		return PATIdentity{}, unavailable
	}
	c.setHeaders(req)
	client := *c.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := doAPIRequest(&client, req)
	if err != nil {
		return PATIdentity{}, unavailable
	}
	defer resp.Body.Close()
	var out PATIdentity
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&out) != nil ||
		out.TokenID == uuid.Nil || out.UserID == uuid.Nil || out.WorkspaceID == uuid.Nil || out.WorkspaceID.String() != c.WorkspaceID {
		return PATIdentity{}, unavailable
	}
	return out, nil
}
