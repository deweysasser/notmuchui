// Package mail holds what the web server and an archive's helper have in
// common: the operations on an archive, their data, and how queries are built.
package mail

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Service is everything that can be done with an archive.
type Service interface {
	Info(context.Context) (Info, error)
	Summary(context.Context) (Summary, error)
	Senders(context.Context, Query) (Senders, error)
	Messages(ctx context.Context, q Query, offset, limit int) (Page, error)
	Message(ctx context.Context, id string) (Message, error)
	// Preview counts what a change would be about, and checks that its tags may
	// be changed at all.
	Preview(context.Context, Query, Tags) (Preview, error)

	// Apply starts a change and returns at once. Change reports its progress.
	Apply(ctx context.Context, who string, r Request) (Change, error)
	// ApplyAll does the same for up to MaxRequests. What each is about is found
	// before the first begins, so that one does not hide messages from the next.
	// Either all start or none.
	ApplyAll(ctx context.Context, who string, r []Request) ([]Change, error)
	// Undo puts removed tags back, so it can need confirmation like Apply.
	Undo(ctx context.Context, who, id string, confirmed bool) (Change, error)
	Change(ctx context.Context, id string) (Change, error)
	Changes(context.Context) ([]Change, error)

	Rules(context.Context) ([]Rule, error)
	// SaveRule adds a rule, or replaces the one with the same ID.
	SaveRule(ctx context.Context, who string, r Rule, confirmed bool) (Rule, error)
	// MoveRule moves a rule by some places; rules run in order.
	MoveRule(ctx context.Context, id string, by int) error
	DeleteRule(ctx context.Context, id string) error
	// Impact counts the mail that rules match, or all rules without any IDs.
	Impact(ctx context.Context, ids []string) (Impact, error)
}

// Info describes the archive's settings.
type Info struct {
	// Program is the version line of the notmuch program.
	Program string `json:"program"`
	NewTag  string `json:"new_tag"`
	// Danger maps tags that need confirmation to the reason.
	Danger map[string]string `json:"danger"`
	// Headers are the extra searchable fields (index.header.*) and the header
	// each holds.
	Headers map[string]string `json:"headers"`
	// RulesFile is what the index job must run.
	RulesFile string `json:"rules_file"`
}

type Summary struct {
	Messages int   `json:"messages"`
	Unread   int   `json:"unread"`
	Tags     []Tag `json:"tags"`
}

type Tag struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// Senders has every sender. A message with several authors counts for each, and
// one without an address for none, so Messages need not be the sum.
type Senders struct {
	Messages int      `json:"messages"`
	List     []Sender `json:"list"`
}

type Sender struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	Count   int    `json:"count"`
}

type Page struct {
	Total int `json:"total"`
	// Empty has the conditions that match nothing even alone, by position.
	// When such a one should leave something out, it does not.
	Empty    []int     `json:"empty,omitempty"`
	Messages []Message `json:"messages"`
}

type Message struct {
	ID      string    `json:"id"`
	Date    time.Time `json:"date"`
	From    string    `json:"from"`
	To      string    `json:"to"`
	Cc      string    `json:"cc,omitempty"`
	Subject string    `json:"subject"`
	// Gone says that the index has the message but its file cannot be read.
	Gone bool     `json:"gone,omitempty"`
	Tags []string `json:"tags"`
	// Folders are relative to the mail root, without cur and new.
	Folders []string `json:"folders,omitempty"`
	// Text and Attachments are only set for a single message.
	Text        string   `json:"text,omitempty"`
	Attachments []string `json:"attachments,omitempty"`
}

// Preview is the state a change is based on. Messages that are added or
// changed later do not belong to it.
type Preview struct {
	Count    int    `json:"count"`
	UUID     string `json:"uuid"`
	Revision uint64 `json:"revision"`
}

// Request asks to change the tags of the messages a preview counted.
type Request struct {
	Query   Query   `json:"query"`
	Tags    Tags    `json:"tags"`
	Preview Preview `json:"preview"`
	// Confirmed says that the user agreed to adding tags in Info.Danger.
	Confirmed bool `json:"confirmed"`
}

type Status string

const (
	Waiting     Status = "waiting"
	Running     Status = "running"
	Done        Status = "done"
	Failed      Status = "failed"
	Interrupted Status = "interrupted"
	Undoing     Status = "undoing"
	Undone      Status = "undone"
)

// Change is a change that was asked for, and what became of it.
type Change struct {
	ID     string    `json:"id"`
	Who    string    `json:"who"`
	When   time.Time `json:"when"`
	Query  Query     `json:"query"`
	Tags   Tags      `json:"tags"`
	Status Status    `json:"status"`
	// Shown is the count in the preview, Matched how many of those were still
	// unchanged, and Changed how many got or lost a tag. Finished is how many
	// of those matched are dealt with.
	Shown    int    `json:"shown"`
	Matched  int    `json:"matched"`
	Changed  int    `json:"changed"`
	Finished int    `json:"finished"`
	Error    string `json:"error,omitempty"`
}

// Busy says whether the change is still on its way.
func (c Change) Busy() bool {
	return c.Status == Waiting || c.Status == Running || c.Status == Undoing
}

// CanUndo says whether there is something to undo.
func (c Change) CanUndo() bool {
	return c.Changed > 0 && (c.Status == Done || c.Status == Failed || c.Status == Interrupted)
}

// MaxRequests is the most changes that can be asked for at once. The history
// must have room for them.
const MaxRequests = 50

// MaxName is the longest name of a rule, in characters.
const MaxName = 200

// CheckName tidies the name of a rule.
func CheckName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || utf8.RuneCountInString(name) > MaxName || !plain(name) {
		return name, Invalid("Give the rule a name of up to %d characters.", MaxName)
	}
	return name, nil
}

// Rule tags new mail.
type Rule struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	Query Query     `json:"query"`
	Tags  Tags      `json:"tags"`
	On    bool      `json:"on"`
	Who   string    `json:"who"`
	When  time.Time `json:"when"`
	// Matches is how many messages match now, new or not. Broken says why
	// notmuch rejects the rule; such a rule is left out of the file.
	Matches int    `json:"matches"`
	Broken  string `json:"broken,omitempty"`
}

// Impact is what rules together would do to the mail that is there.
type Impact struct {
	Rules int `json:"rules"`
	// Messages counts each message once, and Changes those of them without the
	// tags that a rule wants.
	Messages int `json:"messages"`
	Changes  int `json:"changes"`
}

// Kind tells errors apart that the user can do something about.
type Kind string

const (
	KindInvalid  Kind = "invalid"
	KindConflict Kind = "conflict"
	KindMissing  Kind = "missing"
	KindInternal Kind = "internal"
)

// Error has a text for the user. It may contain the query, so it must not be
// logged.
type Error struct {
	Kind Kind   `json:"kind"`
	Text string `json:"text"`
}

func (e *Error) Error() string { return e.Text }

func Invalid(format string, a ...any) error  { return &Error{KindInvalid, fmt.Sprintf(format, a...)} }
func Conflict(format string, a ...any) error { return &Error{KindConflict, fmt.Sprintf(format, a...)} }
func Missing(format string, a ...any) error  { return &Error{KindMissing, fmt.Sprintf(format, a...)} }
func Internal(format string, a ...any) error { return &Error{KindInternal, fmt.Sprintf(format, a...)} }

// AsError returns err as an Error. Others become internal errors with a fixed
// text, as their own may say too much.
func AsError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{KindInternal, "The mail archive took too long to answer."}
	}
	return &Error{KindInternal, "The mail archive could not be reached."}
}
