// Package rpc carries mail.Service over HTTP on a Unix socket, between the web
// server and an archive's helper. The socket's permissions decide who may use
// it; the name of the user is the web server's word.
package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime/debug"
	"slices"
	"time"

	"github.com/rs/zerolog"

	"github.com/deweysasser/notmuchui/internal/mail"
	"github.com/deweysasser/notmuchui/stats"
)

const (
	maxRequest = 1 << 20
	maxAnswer  = 512 << 20
)

// params holds the arguments of every operation; each uses some of them.
type params struct {
	Who       string         `json:"who,omitempty"`
	ID        string         `json:"id,omitempty"`
	IDs       []string       `json:"ids,omitempty"`
	Query     mail.Query     `json:"query,omitempty"`
	Tags      mail.Tags      `json:"tags,omitzero"`
	Offset    int            `json:"offset,omitempty"`
	Limit     int            `json:"limit,omitempty"`
	Request   mail.Request   `json:"request,omitzero"`
	Requests  []mail.Request `json:"requests,omitempty"`
	Rule      mail.Rule      `json:"rule,omitzero"`
	Confirmed bool           `json:"confirmed,omitempty"`
}

type operation func(context.Context, mail.Service, params) (any, error)

// operations is everything a helper does.
var operations = map[string]operation{
	"info":    func(c context.Context, s mail.Service, p params) (any, error) { return s.Info(c) },
	"summary": func(c context.Context, s mail.Service, p params) (any, error) { return s.Summary(c) },
	"senders": func(c context.Context, s mail.Service, p params) (any, error) { return s.Senders(c, p.Query) },
	"messages": func(c context.Context, s mail.Service, p params) (any, error) {
		return s.Messages(c, p.Query, p.Offset, p.Limit)
	},
	"message": func(c context.Context, s mail.Service, p params) (any, error) { return s.Message(c, p.ID) },
	"preview": func(c context.Context, s mail.Service, p params) (any, error) { return s.Preview(c, p.Query, p.Tags) },
	"apply":   func(c context.Context, s mail.Service, p params) (any, error) { return s.Apply(c, p.Who, p.Request) },
	"applyall": func(c context.Context, s mail.Service, p params) (any, error) {
		return s.ApplyAll(c, p.Who, p.Requests)
	},
	"undo": func(c context.Context, s mail.Service, p params) (any, error) {
		return s.Undo(c, p.Who, p.ID, p.Confirmed)
	},
	"change":  func(c context.Context, s mail.Service, p params) (any, error) { return s.Change(c, p.ID) },
	"changes": func(c context.Context, s mail.Service, p params) (any, error) { return s.Changes(c) },
	"rules":   func(c context.Context, s mail.Service, p params) (any, error) { return s.Rules(c) },
	"saverule": func(c context.Context, s mail.Service, p params) (any, error) {
		return s.SaveRule(c, p.Who, p.Rule, p.Confirmed)
	},
	"moverule": func(c context.Context, s mail.Service, p params) (any, error) {
		return nil, s.MoveRule(c, p.ID, p.Offset)
	},
	"deleterule": func(c context.Context, s mail.Service, p params) (any, error) { return nil, s.DeleteRule(c, p.ID) },
	"impact":     func(c context.Context, s mail.Service, p params) (any, error) { return s.Impact(c, p.IDs) },
}

// Handler answers a Client with what s does.
func Handler(s mail.Service, log zerolog.Logger) http.Handler {
	mux := http.NewServeMux()
	for name, op := range operations {
		mux.HandleFunc("POST /v1/"+name, func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			defer func() {
				if p := recover(); p != nil {
					// Logged here, as net/http would log it only at the level of
					// the standard logger, and the web server sees only a failed call.
					log.Error().Str("op", name).Bytes("stack", debug.Stack()).Msg("panic")
					http.Error(w, "", http.StatusInternalServerError)
				}
			}()
			w.Header().Set(buildHeader, build)
			var p params
			d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequest))
			d.DisallowUnknownFields()
			var v any
			err := d.Decode(&p)
			if err != nil {
				err = mail.Invalid("The request cannot be read.")
			} else {
				v, err = op(r.Context(), s, p)
			}
			status := http.StatusOK
			if err != nil {
				e := mail.AsError(err)
				status, v = Status(e.Kind), e
				if e.Kind == mail.KindInternal && r.Context().Err() == nil {
					log.Error().Str("op", name).Str("user", p.Who).Msg("operation failed")
				}
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
			log.Info().Str("op", name).Str("user", p.Who).Int("status", status).Dur("took", time.Since(start)).Send()
		})
	}
	return mux
}

// build tells whether both ends are the same program. They are deployed
// together, so nothing else is promised to work.
var build = func() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	id := info.Main.Version
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			id += " " + s.Value
		}
	}
	return id
}()

const buildHeader = "Notmuchui-Build"

// Status is the HTTP status for a kind of error.
func Status(k mail.Kind) int {
	switch k {
	case mail.KindInvalid:
		return http.StatusUnprocessableEntity
	case mail.KindConflict:
		return http.StatusConflict
	case mail.KindMissing:
		return http.StatusNotFound
	default:
		return http.StatusBadGateway
	}
}

// answerTime is more than any request needs: helpers limit each command, and
// changes do not wait.
const answerTime = 150 * time.Second

// Client is a mail.Service at the other end of a socket.
type Client struct{ http http.Client }

var _ mail.Service = (*Client)(nil)

func NewClient(socket string) *Client {
	return &Client{http.Client{Timeout: answerTime, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", socket)
		},
		MaxIdleConnsPerHost: 8, IdleConnTimeout: time.Minute,
	}}}
}

// call asks the helper for op. It counts and times the calls by op and how
// they ended.
func call[T any](ctx context.Context, c *Client, op string, p params) (T, error) {
	start := time.Now()
	out, err := ask[T](ctx, c, op, p)
	result := "ok"
	var known *mail.Error
	switch {
	case err == nil:
	case ctx.Err() != nil:
		result = "stopped"
	case errors.As(err, &known) && slices.Contains([]mail.Kind{mail.KindInvalid, mail.KindConflict, mail.KindMissing}, known.Kind):
		result = string(known.Kind) // only refusals this program knows: the helper's answer is not trusted
	default:
		result = "failed"
	}
	stats.Count("rpc.calls", 1, stats.T("op", op), stats.T("result", result))
	stats.Since("rpc.duration", start, stats.T("op", op))
	return out, err
}

func ask[T any](ctx context.Context, c *Client, op string, p params) (T, error) {
	var out T
	body, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://archive/v1/"+op, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		return out, errors.Join(mail.Internal("The helper of this archive does not answer. It may be starting; try again shortly."), err)
	}
	defer resp.Body.Close()
	if resp.Header.Get(buildHeader) != build {
		return out, mail.Internal("The helper of this archive is another version of notmuchui. It must be restarted.")
	}
	d := json.NewDecoder(io.LimitReader(resp.Body, maxAnswer))
	if resp.StatusCode != http.StatusOK {
		var e mail.Error
		if d.Decode(&e) != nil || e.Kind == "" {
			return out, fmt.Errorf("the helper answered with status %d", resp.StatusCode)
		}
		return out, &e
	}
	if err := d.Decode(&out); err != nil {
		return out, errors.Join(errors.New("the helper's answer cannot be read"), err)
	}
	return out, nil
}

func (c *Client) Info(ctx context.Context) (mail.Info, error) {
	return call[mail.Info](ctx, c, "info", params{})
}
func (c *Client) Summary(ctx context.Context) (mail.Summary, error) {
	return call[mail.Summary](ctx, c, "summary", params{})
}
func (c *Client) Senders(ctx context.Context, q mail.Query) (mail.Senders, error) {
	return call[mail.Senders](ctx, c, "senders", params{Query: q})
}
func (c *Client) Messages(ctx context.Context, q mail.Query, offset, limit int) (mail.Page, error) {
	return call[mail.Page](ctx, c, "messages", params{Query: q, Offset: offset, Limit: limit})
}
func (c *Client) Message(ctx context.Context, id string) (mail.Message, error) {
	return call[mail.Message](ctx, c, "message", params{ID: id})
}
func (c *Client) Preview(ctx context.Context, q mail.Query, t mail.Tags) (mail.Preview, error) {
	return call[mail.Preview](ctx, c, "preview", params{Query: q, Tags: t})
}
func (c *Client) Apply(ctx context.Context, who string, r mail.Request) (mail.Change, error) {
	return call[mail.Change](ctx, c, "apply", params{Who: who, Request: r})
}
func (c *Client) ApplyAll(ctx context.Context, who string, r []mail.Request) ([]mail.Change, error) {
	return call[[]mail.Change](ctx, c, "applyall", params{Who: who, Requests: r})
}
func (c *Client) Undo(ctx context.Context, who, id string, confirmed bool) (mail.Change, error) {
	return call[mail.Change](ctx, c, "undo", params{Who: who, ID: id, Confirmed: confirmed})
}
func (c *Client) Change(ctx context.Context, id string) (mail.Change, error) {
	return call[mail.Change](ctx, c, "change", params{ID: id})
}
func (c *Client) Changes(ctx context.Context) ([]mail.Change, error) {
	return call[[]mail.Change](ctx, c, "changes", params{})
}
func (c *Client) Rules(ctx context.Context) ([]mail.Rule, error) {
	return call[[]mail.Rule](ctx, c, "rules", params{})
}
func (c *Client) SaveRule(ctx context.Context, who string, r mail.Rule, confirmed bool) (mail.Rule, error) {
	return call[mail.Rule](ctx, c, "saverule", params{Who: who, Rule: r, Confirmed: confirmed})
}
func (c *Client) MoveRule(ctx context.Context, id string, by int) error {
	_, err := call[any](ctx, c, "moverule", params{ID: id, Offset: by})
	return err
}
func (c *Client) DeleteRule(ctx context.Context, id string) error {
	_, err := call[any](ctx, c, "deleterule", params{ID: id})
	return err
}
func (c *Client) Impact(ctx context.Context, ids []string) (mail.Impact, error) {
	return call[mail.Impact](ctx, c, "impact", params{IDs: ids})
}
