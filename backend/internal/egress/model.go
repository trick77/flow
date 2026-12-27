package egress

import "time"

// LogRow is one day's connections of the sandbox to one host and port with one verdict, from one project (empty:
// origin unknown, or the project deleted since). Rows older than LogKeep are pruned.
//
// Table: egress_log
type LogRow struct {
	Day       string // YYYY-MM-DD, UTC
	Host      string
	Port      int
	Verdict   Verdict
	ProjectID string
	Count     int64
	FirstSeen time.Time
	LastSeen  time.Time
}

// RuleRow is one host rule of the sandbox: allow or deny, for the whole sandbox. ProjectID is the project that asked
// first (empty: added by hand, or asked from outside a session); its delete takes the rule with it.
//
// Table: egress_rules
type RuleRow struct {
	ID int64
	// Kind host: Pattern is a host or *.domain. Kind net: an IPv4 network a.b.c.d/n, deny only, no port, refused
	// after resolution in every mode, an allowed host's addresses included.
	Kind      RuleKind
	Pattern   string
	Port      int // 0: 443 and 80
	Verdict   Verdict
	ProjectID string
	SessionID string
	// Asked: answers a question (kept once set). Without a project: asked from outside a session, or by a project
	// deleted before the answer; a rule by hand has none either.
	Asked     bool
	CreatedAt time.Time
}

// Allowance is a host allowed for an hour (HourAllow), running until Until; one per host and port. An ended one is
// kept RecentDays: the host's connections up to its end are no unapproved ones.
//
// Table: egress_allowances
type Allowance struct {
	Host         string
	Port         int // 0: 443 and 80
	Since, Until time.Time
}

// ID names the allowance by its host and port: the same across a restart and when it begins anew.
func (a Allowance) ID() string { return ruleName(a.Host, a.Port) }

// Running reports whether it still allows its host at now.
func (a Allowance) Running(now time.Time) bool { return now.Before(a.Until) }

// HostRow is what the helper model said runs over one host or pattern. An empty Description: asked, the model does
// not know it; never asked again.
//
// Table: egress_hosts
type HostRow struct {
	Host        string
	Description string
	AskedAt     time.Time
}

// RuleKind tells a host rule from an address rule.
type RuleKind string

// Rule kinds.
const (
	KindHost RuleKind = "host"
	KindNet  RuleKind = "net"
)

// Rule is the row as the decision takes it.
func (r RuleRow) Rule() Rule {
	return Rule{Pattern: r.Pattern, Port: r.Port, Allow: r.Verdict == Allow}
}
