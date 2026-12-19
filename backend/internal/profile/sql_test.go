package profile

import (
	"testing"
)

// Get reads the seeded row's defaults; Update changes only the fields it is given; SetConfigSync records a sync, its
// time only when it synced; Agent hands on what the agent reads.
func TestSQL(t *testing.T) {
	s := openSQL(t)
	ctx := t.Context()
	p, err := s.Get(ctx)
	if err != nil || p.TimeZone != "Europe/Zurich" || p.ConfigSyncState != "never" || p.AgentLanguage != "auto" ||
		p.ClaudeAttribution || !p.NotifyNeedsYou || !p.SandboxAutoUpdate || Agent(p).Language != "" {
		t.Fatalf("seeded row %+v, %v", p, err)
	}
	on, text := true, "Commit in small steps."
	p, err = s.Update(ctx, Patch{GitName: ptr("Jan"), ClaudeAttribution: &on, AgentInstructions: &text,
		AgentLanguage: ptr("de-CH")})
	if err != nil || p.GitName != "Jan" || !Agent(p).Attribution || Agent(p).Instructions != text ||
		Agent(p).Language != "de-CH" {
		t.Fatalf("first update %+v, %v", p, err)
	}
	p, err = s.Update(ctx, Patch{SidebarGrouping: ptr("project")})
	if err != nil || p.GitName != "Jan" || !p.ClaudeAttribution || p.SidebarGrouping != "project" {
		t.Fatalf("second update %+v, %v", p, err)
	}
	if err := s.SetConfigSync(ctx, ConfigSync{State: "failed", ErrorCode: "upstream"}); err != nil {
		t.Fatal(err)
	}
	if p, _ = s.Get(ctx); p.ConfigSyncState != "failed" || p.ConfigErrorCode != "upstream" || p.ConfigSyncedAt != nil {
		t.Errorf("failed sync %+v", p)
	}
	if err := s.SetConfigSync(ctx, ConfigSync{State: "synced", Commit: "abc", Files: 3}); err != nil {
		t.Fatal(err)
	}
	if p, _ = s.Get(ctx); p.ConfigSyncState != "synced" || p.ConfigCommit != "abc" || p.ConfigSyncedAt == nil {
		t.Errorf("synced %+v", p)
	}
}
