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
	"strings"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/str"
)

var (
	// ErrNotFound reports a link that does not exist, has expired, or has no
	// visits left.
	ErrNotFound = errors.New("magiclink: no valid link")
	// ErrProtected reports a valid link with an access code. This package cannot
	// check the code, so it does not open such a link.
	ErrProtected = errors.New("magiclink: the link needs an access code")
	// ErrSignature reports an action that is malformed or was not signed with
	// this key.
	ErrSignature = errors.New("magiclink: the signature of the action is not valid")
	// ErrKey reports an application key that is missing or not valid base64.
	ErrKey = errors.New("magiclink: the application key is missing or invalid")
)

// Links makes and finds magic links.
type Links struct {
	key        []byte
	keyErr     error
	connection string
}

// New returns the links of one application. The key is the APP_KEY of Laravel,
// with or without "base64:". The connection names the database connection with the
// magic_links table; empty means the default one.
//
// A missing or invalid key is no error here: Create and Open return ErrKey, so
// that an application without a key starts.
func New(key, connection string) *Links {
	l := &Links{connection: connection}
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
	SignedAction string  `db:"action"`
	AccessCode   *string `db:"access_code"`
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

// Create signs the action and stores a new link for it. It does not delete old
// links, see DeleteExpired.
func (l *Links) Create(ctx context.Context, action Action, limits Limits) (*Link, error) {
	signed, err := l.seal(action)
	if err != nil {
		return nil, err
	}
	// The columns store whole seconds.
	now := date.Now(ctx).UTC().Truncate(time.Second)
	link := &Link{ID: str.UUID(), Token: str.Random(64), MaxVisits: limits.MaxVisits, SignedAction: signed}
	if limits.Lifetime != 0 {
		until := now.Add(limits.Lifetime)
		link.AvailableAt = &until
	}
	if err := db.Table("magic_links").Insert(l.db(ctx), db.Values{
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
	return link, nil
}

// Find returns the valid link for the decoded last part of its URL,
// "<id>:<token>". It does not count a visit.
func (l *Links) Find(ctx context.Context, secret string) (*Link, error) {
	id, rest, _ := strings.Cut(secret, ":")
	token, _, _ := strings.Cut(rest, ":")
	if id == "" || token == "" {
		return nil, ErrNotFound
	}
	link, err := db.Table("magic_links").
		Select("id", "token", "action", "num_visits", "max_visits", "available_at", "access_code").
		WhereEq("id", id).
		WhereRaw("(available_at is null or available_at >= ?)", date.Now(ctx).UTC().Truncate(time.Second)).
		WhereRaw("(max_visits is null or max_visits > num_visits)").
		First[Link](l.db(ctx))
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
	if link.AccessCode != nil {
		return nil, ErrProtected
	}
	return &link, nil
}

// Visit counts one visit. It reports false when no visit was left, for example
// because another request took the last one after Find. Do the action only when it
// reports true, if the action must not run too often.
func (l *Links) Visit(ctx context.Context, id string) (bool, error) {
	n, err := db.Table("magic_links").
		WhereEq("id", id).
		WhereRaw("(max_visits is null or max_visits > num_visits)").
		Increment(l.db(ctx), "num_visits", 1)
	if err != nil {
		return false, fmt.Errorf("magiclink: count the visit: %w", err)
	}
	return n > 0, nil
}

// DeleteExpired deletes the links that expired or have no visits left.
func (l *Links) DeleteExpired(ctx context.Context) error {
	_, err := db.Table("magic_links").
		WhereRaw("(available_at < ? or max_visits <= num_visits)", date.Now(ctx).UTC().Truncate(time.Second)).
		Delete(l.db(ctx))
	if err != nil {
		return fmt.Errorf("magiclink: delete the expired links: %w", err)
	}
	return nil
}

func (l *Links) db(ctx context.Context) context.Context {
	if l.connection == "" {
		return ctx
	}
	return db.Connection(ctx, l.connection)
}
