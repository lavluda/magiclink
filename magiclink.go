// Package magiclink makes and checks one-time links, such as a link in an e-mail
// that signs a user in. It uses the table, the link format and the signed action
// format of the PHP package cesargb/laravel-magiclink, so a PHP application and a
// go.laravel.com application can share the magic_links table.
//
// The application decides what an action means and does it. The package reads no
// environment variables. A Links value is safe for use by many goroutines.
package magiclink

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/str"
)

var columns = []string{"id", "token", "action", "num_visits", "max_visits", "available_at", "access_code"}

var (
	// ErrNotFound reports a link that does not exist, has expired, or has no
	// visits left.
	ErrNotFound = errors.New("magiclink: no valid link")
	// ErrProtected reports a valid link that needs an access code, or another one
	// than the code given. See Links.FindProtected.
	ErrProtected = errors.New("magiclink: the link needs an access code")
	// ErrSignature reports an action that is malformed or was not signed with
	// this key.
	ErrSignature = errors.New("magiclink: the signature of the action is not valid")
	// ErrKey reports an application key that is missing or not valid base64.
	ErrKey = errors.New("magiclink: the application key is missing or invalid")
)

// DefaultLifetime is the lifetime that the PHP package gives a link when the
// caller names none. Here a zero lifetime means that the link does not expire.
const DefaultLifetime = 72 * time.Hour

var uuid = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// Links makes and finds magic links.
type Links struct {
	key           []byte
	keyErr        error
	connection    string
	table         string
	tokenLength   int
	deleteExpired bool
}

// Option changes a setting of New.
type Option func(*Links)

// WithTable names the table; the default is magic_links.
func WithTable(name string) Option { return func(l *Links) { l.table = name } }

// WithTokenLength sets the length of new tokens, from 1 to 255; the default is 64.
// A longer one becomes 255, as in PHP. A length below 1 keeps the default.
func WithTokenLength(length int) Option {
	return func(l *Links) {
		if length > 0 {
			l.tokenLength = min(length, 255)
		}
	}
}

// WithDeleteExpired makes Create delete the expired links first.
func WithDeleteExpired() Option { return func(l *Links) { l.deleteExpired = true } }

// New returns the links of one application. The key is the APP_KEY of Laravel,
// with or without "base64:". The connection names the database connection with the
// magic_links table; empty means the default one.
//
// A missing or invalid key is no error here: Create and Open return ErrKey, so
// that an application without a key starts.
func New(key, connection string, options ...Option) *Links {
	l := &Links{connection: connection, table: "magic_links", tokenLength: 64}
	for _, option := range options {
		option(l)
	}
	l.key, l.keyErr = parseKey(key)
	return l
}

// Link is a row of magic_links.
type Link struct {
	ID          string     `db:"id"`
	Token       string     `db:"token"`
	NumVisits   int64      `db:"num_visits"`
	MaxVisits   *int64     `db:"max_visits"`
	AvailableAt *time.Time `db:"available_at"`
	// SignedAction is the stored action. Read it with Links.Open.
	SignedAction string `db:"action"`
	// AccessCode is the bcrypt hash of the access code; nil means no code.
	AccessCode *string `db:"access_code"`
}

// Secret returns "<id>:<token>", the text that Find takes. It gives access to the
// action, so do not log it.
func (l *Link) Secret() string { return l.ID + ":" + l.Token }

// URL returns the address of the link below a base such as
// "https://app.example.com/magiclink".
func (l *Link) URL(base string) string {
	return strings.TrimRight(base, "/") + "/" + l.ID + "%3A" + l.Token
}

// Limits say how long and how often a link can be used.
type Limits struct {
	// Lifetime is the time until the link expires; zero means that it does not.
	Lifetime time.Duration
	// MaxVisits is the number of visits; nil means no limit. The column of the
	// PHP package holds at most 255.
	MaxVisits *int64
}

// Create signs the action and stores a new link for it, then dispatches Created.
// It deletes the expired links only with the option WithDeleteExpired.
func (l *Links) Create(ctx context.Context, action Action, limits Limits) (*Link, error) {
	signed, err := l.seal(action)
	if err != nil {
		return nil, err
	}
	if l.deleteExpired {
		if err := l.DeleteExpired(ctx); err != nil {
			return nil, err
		}
	}
	// The columns store whole seconds.
	now := date.Now(ctx).UTC().Truncate(time.Second)
	link := &Link{ID: str.UUID(), Token: str.Random(l.tokenLength), MaxVisits: limits.MaxVisits, SignedAction: signed}
	if limits.Lifetime != 0 {
		until := now.Add(limits.Lifetime)
		link.AvailableAt = &until
	}
	if err := db.Table(l.table).Insert(l.db(ctx), db.Values{
		"id":           link.ID,
		"token":        link.Token,
		"action":       link.SignedAction,
		"num_visits":   0,
		"max_visits":   link.MaxVisits,
		"available_at": link.AvailableAt,
		"created_at":   now,
		"updated_at":   now,
	}); err != nil {
		return nil, fmt.Errorf("magiclink: store the link: %w", err)
	}
	if err := event.Dispatch(ctx, Created{Link: *link}); err != nil {
		return nil, fmt.Errorf("magiclink: dispatch the event Created: %w", err)
	}
	return link, nil
}

// Find returns the valid link for the decoded last part of its URL,
// "<id>:<token>". It does not count a visit. A link with an access code gives
// ErrProtected, see FindProtected.
func (l *Links) Find(ctx context.Context, secret string) (*Link, error) {
	link, err := l.findValid(ctx, secret)
	if err != nil {
		return nil, err
	}
	if link.AccessCode != nil {
		return nil, ErrProtected
	}
	return link, nil
}

// Get returns the link for "<id>:<token>", also when it has expired, has no visits
// left or has an access code. Use Find to decide whether a visitor may use a link.
func (l *Links) Get(ctx context.Context, secret string) (*Link, error) {
	return l.first(ctx, secret, func(q *db.Query) *db.Query { return q })
}

func (l *Links) findValid(ctx context.Context, secret string) (*Link, error) {
	return l.first(ctx, secret, func(q *db.Query) *db.Query {
		return q.WhereRaw("(available_at is null or available_at >= ?)", date.Now(ctx).UTC().Truncate(time.Second)).
			WhereRaw("(max_visits is null or max_visits > num_visits)")
	})
}

func (l *Links) first(ctx context.Context, secret string, where func(*db.Query) *db.Query) (*Link, error) {
	id, rest, _ := strings.Cut(secret, ":")
	token, _, _ := strings.Cut(rest, ":")
	// PostgreSQL gives an error for a query with an id that is not a UUID.
	if !uuid.MatchString(id) || token == "" {
		return nil, ErrNotFound
	}
	link, err := where(db.Table(l.table).Select(columns...).WhereEq("id", id)).First[Link](l.db(ctx))
	if db.IsNotFound(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("magiclink: read the link: %w", err)
	}
	// A database can ignore case when it compares text.
	if subtle.ConstantTimeCompare([]byte(link.Token), []byte(token)) != 1 {
		return nil, ErrNotFound
	}
	return &link, nil
}

// Visit counts one visit and dispatches Visited. It reports false when no visit was
// left, for example because another request took the last one after Find. Do the
// action only when it reports true, if the action must not run too often.
func (l *Links) Visit(ctx context.Context, id string) (bool, error) {
	// The PHP column holds at most 255: the count of a link without a limit stops
	// there, because a strict database refuses 256.
	n, err := db.Table(l.table).
		WhereEq("id", id).
		WhereRaw("(max_visits is null or max_visits > num_visits)").
		Update(l.db(ctx), db.Values{"num_visits": db.Raw(
			"case when max_visits is null and num_visits >= 255 then num_visits else num_visits + 1 end")})
	if err != nil {
		return false, fmt.Errorf("magiclink: count the visit: %w", err)
	}
	if n == 0 {
		return false, nil
	}
	if err := event.Dispatch(ctx, Visited{ID: id}); err != nil {
		return true, fmt.Errorf("magiclink: dispatch the event Visited: %w", err)
	}
	return true, nil
}

// DeleteExpired deletes the links that expired or have no visits left. When the
// application listens for Deleted, it deletes them one by one and dispatches the
// event for each; otherwise it uses one statement.
func (l *Links) DeleteExpired(ctx context.Context) error {
	expired := db.Table(l.table).
		WhereRaw("(available_at < ? or max_visits <= num_visits)", date.Now(ctx).UTC().Truncate(time.Second))
	if !event.HasListeners[Deleted](ctx) {
		if _, err := expired.Delete(l.db(ctx)); err != nil {
			return fmt.Errorf("magiclink: delete the expired links: %w", err)
		}
		return nil
	}
	links, err := expired.Select(columns...).Get[Link](l.db(ctx))
	if err != nil {
		return fmt.Errorf("magiclink: read the expired links: %w", err)
	}
	for _, link := range links {
		n, err := db.Table(l.table).WhereEq("id", link.ID).Delete(l.db(ctx))
		if err != nil {
			return fmt.Errorf("magiclink: delete an expired link: %w", err)
		}
		if n == 0 {
			continue // another process deleted it
		}
		if err := event.Dispatch(ctx, Deleted{Link: link}); err != nil {
			return fmt.Errorf("magiclink: dispatch the event Deleted: %w", err)
		}
	}
	return nil
}

// DeleteAll deletes every link, also the valid ones. It dispatches no event.
func (l *Links) DeleteAll(ctx context.Context) error {
	if _, err := db.Table(l.table).WhereNotNull("id").Delete(l.db(ctx)); err != nil {
		return fmt.Errorf("magiclink: delete all links: %w", err)
	}
	return nil
}

func (l *Links) db(ctx context.Context) context.Context {
	if l.connection == "" {
		return ctx
	}
	return db.Connection(ctx, l.connection)
}
