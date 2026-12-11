package supervisor

import (
	"context"
	"fmt"

	"github.com/trick77/flow/internal/egressd"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// noProxy is what never goes through Flow's proxy, which refuses all of it: the sandbox itself, private networks
// (the agent's Docker containers on 172.17/16 and up, the LAN), and local-only names; proxyEnv adds the sandbox's
// address. CIDR entries are honoured by curl (7.86+, so git and pip through libcurl/requests), Go and Python; Node's
// NODE_USE_ENV_PROXY matches names and exact addresses only, so a Node client reaching a container by address still
// goes to the proxy and gets its 403.
const noProxy = "localhost,127.0.0.1,::1,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,.local,.internal,.localhost"

// newEgress is the real egress manager (run's): its files on /run, networkd reloaded through networkctl.
func (s *Supervisor) newEgress() *egressd.Manager {
	m := egressd.NewManager(egressd.Options{
		StatePath: s.p(layout.EgressState), PoolPath: s.p(layout.EgressPool), DropIn: s.p(layout.EgressDropIn),
		Reload: func(ctx context.Context) error {
			_, err := s.o.Run.Run(ctx, Cmd{Name: "networkctl", Args: []string{"reload"}})
			return err
		},
		Log: s.o.Log.With("area", "egress"),
	})
	// opencode serve's environment follows the engaged setting (openCodeEnvPlan).
	m.Changed = s.kickOpenCode
	return m
}

// egressSetting is the setting units started now get, nil while egress is not engaged (off, or the probe failed).
func (s *Supervisor) egressSetting() *flowdproto.Egress {
	if s.o.Egress == nil {
		return nil
	}
	return s.o.Egress.ForUnits()
}

// proxyEnv is a unit's environment for Flow's proxy: both spellings (curl reads only the lower-case http_proxy),
// userinfo s-<session>: with an empty password when the unit is a session's (git, wget and pip need the empty
// password to send it, git also the auth method), Node's opt-in, and the sandbox itself left out. nil without a proxy.
func proxyEnv(e *flowdproto.Egress, session string) [][2]string {
	if e == nil || e.Proxy == "" {
		return nil
	}
	u := "http://" + e.Proxy
	if session != "" {
		u = "http://s-" + session + ":@" + e.Proxy
	}
	no := noProxy
	if e.Address != "" {
		no += "," + e.Address
	}
	return [][2]string{{"HTTP_PROXY", u}, {"HTTPS_PROXY", u}, {"http_proxy", u}, {"https_proxy", u},
		{"GIT_HTTP_PROXY_AUTHMETHOD", "basic"}, {"NODE_USE_ENV_PROXY", "1"}, {"NO_PROXY", no},
		{"no_proxy", no}}
}

// gitProxyEnv is flowd's own git calls' (clone, fetch, push as root or the agent): the proxy without userinfo.
func (s *Supervisor) gitProxyEnv() []string {
	var out []string
	for _, kv := range proxyEnv(s.egressSetting(), "") {
		out = append(out, kv[0]+"="+kv[1])
	}
	return out
}

// EgressStatus implements flowdproto.API.
func (s *Supervisor) EgressStatus(ctx context.Context, direct string) (flowdproto.EgressStatus, error) {
	if s.o.Egress == nil {
		return flowdproto.EgressStatus{}, &codeError{code: flowdproto.CodeNotImplemented,
			err: fmt.Errorf("%w: egress has no manager in this flowd", flowdproto.ErrNotImplemented)}
	}
	return s.o.Egress.Status(ctx, direct), nil
}
