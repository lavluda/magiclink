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
// ErrProtected when the code is wrong.
//
// It does not limit the tries: only Handler does. Without a limit a visitor who has the
// link can try codes until one fits, so count each try before you call FindProtected:
//
//	link, err := links.Get(ctx, secret)
//	if err != nil {
//		return err
//	}
//	key := "access-code:" + link.ID
//	if _, err := rate.Attempt(ctx, key, rate.Per(5, 5*time.Minute)); err != nil {
//		return err // too many tries, or the cache failed
//	}
//	link, err = links.FindProtected(ctx, secret, code)
//
// Call rate.Clear(ctx, key) after a right code. Use the id of the link as the key and
// not the secret, because different secrets can name one link.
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
