package magiclink_test

import (
	"context"
	"fmt"
	"time"

	"go.laravel.com/rate"

	"github.com/lavluda/magiclink"
)

// findLimited is FindProtected with at most 5 tries of a code per link in 5 minutes.
// Do not call it inside db.Transaction: a rollback can undo the count.
func findLimited(ctx context.Context, links *magiclink.Links, secret, code string) (*magiclink.Link, error) {
	link, err := links.Get(ctx, secret)
	if err != nil {
		return nil, err
	}
	if link.AccessCode == nil || code == "" {
		return links.FindProtected(ctx, secret, code) // no try of a code
	}
	// The key is the id and not the secret, because different secrets can name one link.
	key := "access-code:" + link.ID
	if _, err := rate.Attempt(ctx, key, rate.Per(5, 5*time.Minute)); err != nil {
		return nil, err // too many tries, or the cache failed
	}
	link, err = links.FindProtected(ctx, secret, code)
	if err != nil {
		return nil, err
	}
	return link, rate.Clear(ctx, key)
}

// Count each try before FindProtected compares the code.
func ExampleLinks_FindProtected() {
	var (
		ctx          context.Context // of the request
		links        *magiclink.Links
		secret, code string // from the visitor
	)
	link, err := findLimited(ctx, links, secret, code)
	fmt.Println(link, err)
}
