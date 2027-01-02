// Package privatechat defines the optional, server-owned direct chat binding.
package privatechat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

const Env = "MULTICA_PRIVATE_CHAT"

type Binding struct {
	Owner       pgtype.UUID `json:"owner_id"`
	Workspace   pgtype.UUID `json:"workspace_id"`
	Agent       pgtype.UUID `json:"agent_id"`
	Service     pgtype.UUID `json:"service_id"`
	Token       pgtype.UUID `json:"service_token_id"`
	Instruction string      `json:"instruction"`
}

func Load() (Binding, bool) {
	var b Binding
	if json.Unmarshal([]byte(os.Getenv(Env)), &b) != nil || strings.TrimSpace(b.Instruction) == "" || b.Service == b.Owner {
		return Binding{}, false
	}
	for _, id := range []pgtype.UUID{b.Owner, b.Workspace, b.Agent, b.Service, b.Token} {
		if !id.Valid || id.Bytes == uuid.Nil {
			return Binding{}, false
		}
	}
	return b, true
}

// Dedicated IDs cannot be selected by the scheduler or chat clients.
func (b Binding) Session() pgtype.UUID {
	return digestID(sha256.Sum256([]byte("private-chat/" + b.Workspace.String() + "/" + b.Owner.String() + "/" + b.Agent.String())))
}

// Recognize a dedicated chat even after the binding has been disabled.
func Dedicated(session, workspace, owner, agent pgtype.UUID) bool {
	return session.Valid && session.Bytes[6]>>4 == 8 &&
		session == (Binding{Workspace: workspace, Owner: owner, Agent: agent}).Session()
}

func digestID(d [32]byte) pgtype.UUID {
	var id pgtype.UUID
	copy(id.Bytes[:], d[:16])
	id.Bytes[6] = id.Bytes[6]&15 | 0x80
	id.Bytes[8] = id.Bytes[8]&63 | 0x80
	id.Valid = true
	return id
}

func WakeKey(key string) (pgtype.UUID, []byte) {
	if key == "" || strings.TrimSpace(key) != key {
		return pgtype.UUID{}, nil
	}
	sum := sha256.Sum256([]byte(key))
	return digestID(sum), sum[:]
}

type originKey struct{}

const (
	NativeLogin  = "native_login"
	MachineInput = "machine_input"
)

func WithOrigin(ctx context.Context, origin string) context.Context {
	return context.WithValue(ctx, originKey{}, origin)
}
func Origin(ctx context.Context) string {
	origin, _ := ctx.Value(originKey{}).(string)
	return origin
}

func Silent(ctxJSON []byte, body string) bool {
	return strings.TrimSpace(body) == "MULTICA_PRIVATE_SILENT" && IsWake(ctxJSON)
}

// IsReview is a suppression marker, never an authorization grant.
func IsReview(ctxJSON []byte) bool {
	if !bytes.Contains(ctxJSON, []byte("private_review_of")) {
		return false
	}
	var marker struct {
		Review json.RawMessage `json:"private_review_of"`
	}
	return json.Unmarshal(ctxJSON, &marker) == nil && marker.Review != nil
}

func IsRepair(ctxJSON []byte) bool {
	var meta struct {
		Repair json.RawMessage `json:"private_repair_of"`
	}
	return bytes.Contains(ctxJSON, []byte("private_repair_of")) && json.Unmarshal(ctxJSON, &meta) == nil && meta.Repair != nil
}

func IsWake(ctxJSON []byte) bool {
	var meta struct {
		PrivateWake bool `json:"private_wake"`
	}
	return json.Unmarshal(ctxJSON, &meta) == nil && meta.PrivateWake
}

// Both endpoints round up: stored timestamps have microsecond precision.
func Boundary(raw string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, raw)
	if t.Nanosecond()%1000 != 0 {
		t = t.Truncate(time.Microsecond).Add(time.Microsecond)
	}
	return t, err
}
