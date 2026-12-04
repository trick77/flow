package profile

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/store"
)

// Get reads the one row the migration seeds, defaults first, then what was written to it.
func TestSQL_Get(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := SQL{DB: db}
	p, err := s.Get(t.Context())
	if err != nil || p.GitName != "" || p.FormatLocale != "en-CH" || p.ConfigSyncState != "never" ||
		p.ConfigSyncedAt != nil || p.UpdatedAt.IsZero() {
		t.Fatalf("seeded row %+v, %v", p, err)
	}
	if _, err := db.ExecContext(t.Context(), `UPDATE owner_profile SET git_name = 'Jan', git_email = 'jan@example.com',
		config_synced_at = '2026-11-27T10:00:00.000Z'`); err != nil {
		t.Fatal(err)
	}
	if p, err = s.Get(t.Context()); err != nil || p.GitName != "Jan" || p.GitEmail != "jan@example.com" ||
		p.ConfigSyncedAt == nil {
		t.Errorf("updated row %+v, %v", p, err)
	}
}

// Claude's attribution is off until the owner turns it on, and a patch without the field leaves it as it is.
func TestSQL_ClaudeAttribution(t *testing.T) {
	s := openSQL(t)
	ctx := t.Context()
	if p, err := s.Get(ctx); err != nil || p.ClaudeAttribution || Agent(p).Attribution {
		t.Fatalf("seeded row %+v, %v: attribution on", p, err)
	}
	on, off := true, false
	if p, err := s.Update(ctx, Patch{ClaudeAttribution: &on}); err != nil || !p.ClaudeAttribution || !Agent(p).Attribution {
		t.Fatalf("turned on: %+v, %v", p, err)
	}
	if p, err := s.Update(ctx, Patch{GitName: ptr("Jan")}); err != nil || !p.ClaudeAttribution {
		t.Errorf("another field turned it off: %+v, %v", p, err)
	}
	if p, err := s.Update(ctx, Patch{ClaudeAttribution: &off}); err != nil || p.ClaudeAttribution {
		t.Errorf("turned off: %+v, %v", p, err)
	}
}

// The notification switches are all on in a fresh database; each is turned off and on by itself, a patch without it
// leaves it as it is.
func TestSQL_NotifySwitches(t *testing.T) {
	s := openSQL(t)
	ctx := t.Context()
	switches := func(p Profile) [4]bool {
		return [4]bool{p.NotifyNeedsYou, p.NotifyTurnDone, p.NotifyTurnFailed, p.NotifySystem}
	}
	p, err := s.Get(ctx)
	if err != nil || switches(p) != [4]bool{true, true, true, true} {
		t.Fatalf("seeded row %v, %v: not all on", switches(p), err)
	}
	off, on := false, true
	for i, patch := range []Patch{{NotifyNeedsYou: &off}, {NotifyTurnDone: &off}, {NotifyTurnFailed: &off},
		{NotifySystem: &off}} {
		p, err := s.Update(ctx, patch)
		want := [4]bool{true, true, true, true}
		want[i] = false
		if err != nil || switches(p) != want {
			t.Errorf("switch %d off: %v, %v", i, switches(p), err)
		}
		if p, err = s.Update(ctx, Patch{GitName: ptr("Jan")}); err != nil || switches(p) != want {
			t.Errorf("another field changed switch %d: %v, %v", i, switches(p), err)
		}
		if _, err := s.Update(ctx, Patch{NotifyNeedsYou: &on, NotifyTurnDone: &on, NotifyTurnFailed: &on,
			NotifySystem: &on}); err != nil {
			t.Fatal(err)
		}
	}
	if p, err = s.Get(ctx); err != nil || switches(p) != [4]bool{true, true, true, true} {
		t.Errorf("all on again: %v, %v", switches(p), err)
	}
}

// The agent language is stored beside the UI language; auto reaches the agent as no preference. The table refuses
// a value it does not know.
func TestSQL_AgentLanguage(t *testing.T) {
	s := openSQL(t)
	ctx := t.Context()
	if p, err := s.Get(ctx); err != nil || p.AgentLanguage != "auto" || Agent(p).Language != "" {
		t.Fatalf("seeded row %+v, %v", p, err)
	}
	p, err := s.Update(ctx, Patch{AgentLanguage: ptr("de-CH")})
	if err != nil || p.AgentLanguage != "de-CH" || p.Language != "en" || Agent(p).Language != "de-CH" {
		t.Fatalf("Swiss German: %+v, %v", p, err)
	}
	if _, err := s.Update(ctx, Patch{AgentLanguage: ptr("fr")}); err == nil {
		t.Error("the table's check accepted a language it does not know")
	}
}

// The default model: none in the seeded row, stored as given, held to 200 bytes by the table.
func TestSQL_DefaultModel(t *testing.T) {
	s := openSQL(t)
	ctx := t.Context()
	if p, err := s.Get(ctx); err != nil || p.DefaultModel != "" {
		t.Fatalf("seeded row %+v, %v", p, err)
	}
	p, err := s.Update(ctx, Patch{DefaultModel: ptr("orchestrated")})
	if err != nil || p.DefaultModel != "orchestrated" || p.AgentLanguage != "auto" {
		t.Fatalf("orchestrated: %+v, %v", p, err)
	}
	if _, err := s.Update(ctx, Patch{DefaultModel: ptr(strings.Repeat("m", 201))}); err == nil {
		t.Error("the table's check accepted more than 200 bytes")
	}
}

// The standing instructions are stored as given and reach the agent; the table holds them to 4000 bytes too.
func TestSQL_AgentInstructions(t *testing.T) {
	s := openSQL(t)
	ctx := t.Context()
	if p, err := s.Get(ctx); err != nil || p.AgentInstructions != "" || Agent(p).Instructions != "" {
		t.Fatalf("seeded row %+v, %v", p, err)
	}
	text := "Commit in small steps.\nRun the tests first."
	if p, err := s.Update(ctx, Patch{AgentInstructions: &text}); err != nil || p.AgentInstructions != text ||
		Agent(p).Instructions != text {
		t.Fatalf("stored %+v, %v", p, err)
	}
	if _, err := s.Update(ctx, Patch{AgentInstructions: ptr(strings.Repeat("ä", MaxInstructions/2+1))}); err == nil {
		t.Error("the table's check accepted more than 4000 bytes")
	}
}
