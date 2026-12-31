package privatechat

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

func TestPrivateChatBinding(t *testing.T) {
	id := func() pgtype.UUID { return pgtype.UUID{Bytes: uuid.New(), Valid: true} }
	b := Binding{Owner: id(), Workspace: id(), Agent: id(), Service: id(), Token: id(), Instruction: "Check privately"}
	data, _ := json.Marshal(b)
	t.Setenv(Env, string(data))
	if got, ok := Load(); !ok || got != b {
		t.Fatal("valid binding rejected")
	}
	sid := b.Session()
	for _, field := range []*pgtype.UUID{&b.Agent, &b.Owner, &b.Workspace} {
		old := *field
		*field = id()
		if b.Session() == sid {
			t.Fatal("confused session")
		}
		*field = old
	}
	b.Service = b.Owner
	invalid, _ := json.Marshal(b)
	for _, raw := range []string{"", "{}", "null", "bad", string(invalid)} {
		t.Setenv(Env, raw)
		if _, ok := Load(); ok {
			t.Fatal("accepted invalid binding")
		}
	}
	first, _ := WakeKey("a")
	replay, _ := WakeKey("a")
	next, _ := WakeKey("b")
	invalidKey, _ := WakeKey(" ")
	if !first.Valid || first != replay || first == next || invalidKey.Valid {
		t.Fatal("key scope")
	}
}

func TestPrivateChatSilentAndBoundaries(t *testing.T) {
	const marker = "MULTICA_PRIVATE_SILENT"
	meta := []byte(`{"private_wake":true}`)
	if Silent(nil, marker) || Silent(meta, "reply") || Silent(meta, marker+" more") || !Silent(meta, " "+marker+"\n") {
		t.Fatal("silent scope")
	}
	for _, s := range []string{"2025-01-01T00:00:00.000000001Z", "2025-01-01T08:00:00.000001+08:00"} {
		got, err := Boundary(s)
		if err != nil || !got.Equal(time.Date(2025, 1, 1, 0, 0, 0, 1000, time.UTC)) {
			t.Fatal(got, err)
		}
	}
	if _, err := Boundary("no zone"); err == nil {
		t.Fatal("invalid date")
	}
}
