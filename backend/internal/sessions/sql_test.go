package sessions

import (
	"testing"
)

func TestSQL_GetByShortID(t *testing.T) {
	r := newRig(t)
	st := r.svc.Store.(SQL)
	mk := func(id, name string) {
		t.Helper()
		if err := st.Create(t.Context(), Session{ID: id, ProjectID: "p1", Name: name, Provider: "claude", Model: "m",
			Mode: "auto", Branch: "flow/" + name}, nil); err != nil {
			t.Fatal(err)
		}
	}
	mk("0190a1b2-c3d4-7e5f-8a9b-0123456789ab", "one")
	mk("0190a1b2-c3d4-7e5f-8a9b-aaaaaaaaaaaa", "two")
	mk("0190ffff-c3d4-7e5f-8a9b-aaaaaaaaaaaa", "three")
	for _, tc := range []struct {
		short string
		want  int
	}{
		{"0123456789ab", 1},
		{"aaaaaaaaaaaa", 2},
		{"bbbbbbbbbbbb", 0},
		{"%", 0},
		{"0123456789AB", 0},
		{"456789ab", 0},
	} {
		got, err := st.GetByShortID(t.Context(), tc.short)
		if err != nil || len(got) != tc.want {
			t.Errorf("GetByShortID(%q) = %d sessions, %v; want %d", tc.short, len(got), err, tc.want)
		}
	}
	if got, _ := st.GetByShortID(t.Context(), "0123456789ab"); len(got) == 1 && got[0].Name != "one" {
		t.Errorf("matched %q", got[0].Name)
	}
}
