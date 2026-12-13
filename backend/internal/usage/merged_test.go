package usage

import (
	"testing"
	"time"
)

func TestMerges(t *testing.T) {
	at := func(s string) time.Time {
		x, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	a, b := "2026-12-01T10:00:00Z", "2026-12-02T10:00:00Z"
	cases := []struct {
		name, course string
		want         []time.Time
	}{
		{"no course", ``, nil},
		{"not json", `{`, nil},
		{"merge done", `{"steps":[{"id":"gate","state":"done","round":1,"at":"` + b + `"},` +
			`{"id":"merge","state":"done","round":1,"at":"` + a + `"}]}`, []time.Time{at(a)}},
		{"merge refused", `{"steps":[{"id":"merge","state":"refused","round":1,"at":"` + a + `"}]}`, nil},
		{"merge pending", `{"steps":[{"id":"merge","state":"pending","round":0}]}`, nil},
		{"pull merged", `{"steps":[],"pull":{"number":7,"mergedAt":"` + a + `"}}`, []time.Time{at(a)}},
		{"pull open", `{"steps":[],"pull":{"number":7}}`, nil},
		{"one of the pulls merged", `{"steps":[],"pulls":[{"number":7},{"number":8,"mergedAt":"` + a + `"}]}`,
			[]time.Time{at(a)}},
		{"earlier cycles", `{"steps":[{"id":"merge","state":"pending","round":0}],` +
			`"earlier":[{"seq":12,"mergedAt":"` + a + `"},{"seq":20},{"seq":30,"mergedAt":"` + b + `"}]}`,
			[]time.Time{at(a), at(b)}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { same(t, "merges", merges(c.course), c.want) })
	}
}
