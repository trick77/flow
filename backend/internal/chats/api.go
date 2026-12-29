package chats

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/apphub"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/relay"
)

// API implements httpapi.Chats.
type API struct {
	httpapi.NotImplemented
	Service *Service
	// Hub is the app hub: a sandbox change wakes a chat stream waiting on a sandbox that does not run.
	Hub *apphub.Hub[apitypes.AppEvent]
	// Retry, MaxRetry and Heartbeat are the chat stream's redial waits and keepalive (the timeline's defaults).
	Retry, MaxRetry, Heartbeat time.Duration
}

var _ httpapi.Chats = (*API)(nil)

// readWait bounds one file read from the sandbox (as the log's and the attachments' reads).
const readWait = 30 * time.Second

// svgName is a file name the chat's directory may serve: a bare .svg name (no slash), never a dot name and never
// one carrying "..".
var svgName = regexp.MustCompile(`^[A-Za-z0-9._-]+\.svg$`)

func view(c Chat) apitypes.Chat {
	return apitypes.Chat{ID: c.ID, Title: c.Title, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
		Running: c.Running, Failed: c.Failed, Unread: c.Unread()}
}

// notFound is the API's answer for a chat that is not there (unknown or removed).
func notFound(err error) error {
	if errors.Is(err, ErrNotFound) {
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	return err
}

// ListChats implements httpapi.Chats: at most five, newest first.
func (a *API) ListChats(w http.ResponseWriter, r *http.Request) {
	list, err := a.Service.List(r.Context())
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	out := make([]apitypes.Chat, 0, len(list))
	for _, c := range list {
		out = append(out, view(c))
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// CreateChat implements httpapi.Chats: the chat with its first question asked.
func (a *API) CreateChat(w http.ResponseWriter, r *http.Request) {
	var in apitypes.ChatQuestion
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	c, err := a.Service.Create(r.Context(), in.Text)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusCreated, view(c))
}

// AskChat implements httpapi.Chats: the next question of a chat whose last answer ended.
func (a *API) AskChat(w http.ResponseWriter, r *http.Request) {
	var in apitypes.ChatQuestion
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if err := a.Service.Ask(r.Context(), r.PathValue("chatId"), in.Text); err != nil {
		httpapi.WriteError(w, notFound(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// InterruptChat implements httpapi.Chats: the running answer stops; nothing runs, nothing to stop.
func (a *API) InterruptChat(w http.ResponseWriter, r *http.Request) {
	if err := a.Service.Interrupt(r.Context(), r.PathValue("chatId")); err != nil {
		httpapi.WriteError(w, notFound(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// MarkChatSeen implements httpapi.Chats: the owner has seen the chat's answers.
func (a *API) MarkChatSeen(w http.ResponseWriter, r *http.Request) {
	if err := a.Service.Seen(r.Context(), r.PathValue("chatId")); err != nil {
		httpapi.WriteError(w, notFound(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// StreamChatEvents implements httpapi.Chats: the chat's events as the session stream relays them (relay.Stream),
// for a known chat. One whose chat is gone (removed, deleted) ends the stream.
func (a *API) StreamChatEvents(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("chatId")
	if _, err := a.Service.Store.Get(r.Context(), id); err != nil {
		httpapi.WriteError(w, notFound(err))
		return
	}
	relay.Stream{Hub: a.Hub, Warm: a.Service.Sandboxes.Warm, Log: a.Service.Log, Retry: a.Retry,
		MaxRetry: a.MaxRetry, Heartbeat: a.Heartbeat,
		Gone: func(ctx context.Context) bool {
			_, err := a.Service.Store.Get(ctx, id)
			return errors.Is(err, ErrNotFound)
		}}.Serve(w, r, id)
}

// ReadChatFile implements httpapi.Chats: one SVG of the chat's directory, for the answer to show. Only a live
// chat's file goes out — the id is looked up first, as the stream's, so no session's and no removed chat's file is
// served — and only a bare .svg name of the directory; a sandbox that does not run is never started for it (503, as
// the log and the attachments read). flowd's headers never travel: the answer carries its own, and only a 200 body
// goes out.
func (a *API) ReadChatFile(w http.ResponseWriter, r *http.Request) {
	id, name := r.PathValue("chatId"), r.PathValue("name")
	if _, err := a.Service.Store.Get(r.Context(), id); err != nil {
		httpapi.WriteError(w, notFound(err))
		return
	}
	if !svgName.MatchString(name) || strings.HasPrefix(name, ".") || strings.Contains(name, "..") {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeNotFound, ""))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), readWait)
	defer cancel()
	api, err := a.Service.Sandboxes.Warm(ctx)
	if err != nil {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error()))
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/"+name, nil)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	rec := &captured{}
	api.Files(id).ServeHTTP(rec, req)
	if rec.code != http.StatusOK {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeNotFound, ""))
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/svg+xml")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Disposition", "attachment")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(rec.body.Bytes()) //nolint:errcheck // a file of the chat's own directory, served as it is
}

// proposalView is a proposal as the API answers it: results is never null.
func proposalView(p Proposal) apitypes.ChatProposal {
	results := p.Results
	if results == nil {
		results = []apitypes.ChatProposalResult{}
	}
	items := p.Items
	if items == nil {
		items = []apitypes.ChatProposalItem{}
	}
	return apitypes.ChatProposal{ID: p.ID, ChatID: p.ChatID, Action: p.Action, Items: items, CreatedAt: p.CreatedAt,
		AppliedAt: p.AppliedAt, Results: results}
}

// GetChatProposal implements httpapi.Chats: one proposal of a live chat, applied or not.
func (a *API) GetChatProposal(w http.ResponseWriter, r *http.Request) {
	p, err := a.Service.Proposal(r.Context(), r.PathValue("chatId"), r.PathValue("proposalId"))
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, proposalView(p))
}

// ApplyChatProposal implements httpapi.Chats: the owner's one click on a proposal, with its results.
func (a *API) ApplyChatProposal(w http.ResponseWriter, r *http.Request) {
	var in apitypes.ChatProposalApply
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	p, err := a.Service.Apply(r.Context(), r.PathValue("chatId"), r.PathValue("proposalId"), in.Items)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, proposalView(p))
}

// captured keeps a handler's answer instead of writing it out: only the bytes are taken, never its status or its
// headers (flowd's own must not reach the browser).
type captured struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (c *captured) Header() http.Header {
	if c.header == nil {
		c.header = http.Header{}
	}
	return c.header
}

func (c *captured) WriteHeader(code int) {
	if c.code == 0 {
		c.code = code
	}
}

func (c *captured) Write(b []byte) (int, error) {
	if c.code == 0 {
		c.code = http.StatusOK
	}
	return c.body.Write(b)
}
