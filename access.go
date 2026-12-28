package magiclink

import (
	"context"
	"errors"
	"fmt"

	"go.laravel.com/db"
	"go.laravel.com/hash"
)

// Protect sets the access code of a link. It stores a bcrypt hash that the PHP
// package can check too. The code has 1 to 72 bytes.
func (l *Links) Protect(ctx context.Context, link *Link, code string) error {
	if code == "" {
		return errors.New("magiclink: the access code is empty")
	}
	hashed, err := hash.Make(ctx, code)
	if err != nil {
		return fmt.Errorf("magiclink: hash the access code: %w", err)
	}
	n, err := db.Table(l.table).WhereEq("id", link.ID).Update(l.db(ctx), db.Values{"access_code": hashed})
	if err != nil {
		return fmt.Errorf("magiclink: store the access code: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	link.AccessCode = &hashed
	return nil
}

// CheckCode reports whether the code opens the link. Every code opens a link that
// has none.
func (l *Link) CheckCode(code string) bool {
	return l.AccessCode == nil || hash.Check(code, *l.AccessCode)
}

// FindProtected is Find for a link that can have an access code. It returns
// ErrProtected when the code is wrong. Limit the number of tries of a visitor.
func (l *Links) FindProtected(ctx context.Context, secret, code string) (*Link, error) {
	link, err := l.findValid(ctx, secret)
	if err != nil {
		return nil, err
	}
	if !link.CheckCode(code) {
		return nil, ErrProtected
	}
	return link, nil
}
